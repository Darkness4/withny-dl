package secret

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"time"

	"golang.org/x/crypto/pbkdf2"

	"github.com/Darkness4/withny-dl/withny/api"
)

var _ api.CredentialsCache = (*FileCache)(nil)

var (
	// Hard-coded private key to encrypt the credentials. This is obviously not secure but permits avoiding plain text credentials.
	hardcodedSecret = []byte(
		"withny-dl-secret-key-0123456789a",
	)
)

const saltSize = 16

// DeriveKey derives a 32-byte AES key from the secret key using PBKDF2.
func deriveKey(secret []byte) []byte {
	// PBKDF2 is used to derive a key from the secret key
	salt := make([]byte, saltSize) // You can use a random salt in production
	return pbkdf2.Key(secret, salt, 100000, 32, sha256.New)
}

// Encrypt creates a new EncryptWriter.
func Encrypt(w io.Writer, secret []byte, plaintext []byte) error {
	// Derive the key from the secret
	key := deriveKey(secret)

	// Create AES cipher
	block, err := aes.NewCipher(key)
	if err != nil {
		return fmt.Errorf("cannot create cipher: %w", err)
	}

	// Create GCM cipher
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return fmt.Errorf("cannot create GCM cipher: %w", err)
	}

	// Generate nonce
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return fmt.Errorf("cannot generate nonce: %w", err)
	}

	// Storing the nonce in the ciphertext since we have no storage.
	ciphertext := gcm.Seal(nonce, nonce, plaintext, nil)

	_, err = w.Write(ciphertext)
	return err
}

// Decrypt reads the encrypted data from the reader and returns the decrypted data.
func Decrypt(r io.Reader, secret []byte) ([]byte, error) {
	// Derive the key from the secret
	key := deriveKey(secret)

	// Create AES cipher
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("cannot create AES cipher: %w", err)
	}

	// Create GCM cipher
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("cannot create GCM cipher: %w", err)
	}

	// Read the nonce from the reader (it will be the first part of the encrypted data)
	nonce := make([]byte, gcm.NonceSize())
	_, err = io.ReadFull(r, nonce)
	if err != nil {
		return nil, fmt.Errorf("cannot read nonce: %w", err)
	}

	// Read the ciphertext from the reader
	ciphertext, err := io.ReadAll(r)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("cannot read ciphertext: %w", err)
	}

	// Decrypt the data
	plainText, err := gcm.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		return nil, fmt.Errorf("cannot decrypt data: %w", err)
	}

	return plainText, nil
}

// FileCache is a secret cache that reads from a file.
type FileCache struct {
	FilePath string
	Secret   []byte
	mu       sync.RWMutex
}

// NewFileCache creates a new file cache.
func NewFileCache(filePath string, secret string) *FileCache {
	return &FileCache{
		FilePath: filePath,
		Secret:   []byte(secret),
	}
}

func (f *FileCache) get() (api.CachedCredentials, error) {
	var creds api.CachedCredentials
	file, err := os.Open(f.FilePath)
	if err != nil {
		if os.IsNotExist(err) {
			return creds, errors.New("file does not exist")
		}
		return creds, err
	}
	defer file.Close()

	decrypted, err := Decrypt(file, hardcodedSecret)
	if err != nil {
		return creds, err
	}

	if err := json.Unmarshal(decrypted, &creds); err != nil {
		return creds, err
	}
	return creds, nil
}

// Get reads the credentials from a file.
func (f *FileCache) Get() (api.CachedCredentials, error) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.get()
}

// Set writes the credentials to a file.
//
// To avoid erasing the credentials file, it will reads the current credentials and merge the new credentials.
func (f *FileCache) Set(creds api.Credentials) error {
	if creds.SessionToken == "" {
		panic("Set was called when sessiontoken was empty! Call the developer!")
	}
	f.mu.Lock()
	defer f.mu.Unlock()

	current, err := f.get()
	if err != nil {
		return err
	}

	file, err := os.OpenFile(f.FilePath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0600)
	if err != nil {
		return err
	}
	defer file.Close()

	oldToken := current.SessionToken
	current.SessionToken = creds.SessionToken
	// Reset the expiry tracking when the session token changes.
	if current.SessionFirstSeenAt.IsZero() || oldToken != creds.SessionToken {
		current.SessionFirstSeenAt = time.Now()
		current.SessionExpiryAlerted = false
	}

	// Encrypt the JSON data and write it to the writer
	decrypted, err := json.Marshal(current)
	if err != nil {
		return err
	}

	return Encrypt(file, hardcodedSecret, decrypted)
}

// Init store the hash of the original credentials.
//
// This is used for invalidation in case the user changes the origianl credentials.
func (f *FileCache) Init(hash string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	file, err := os.OpenFile(f.FilePath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0600)
	if err != nil {
		return err
	}
	defer file.Close()

	cached := api.CachedCredentials{
		Credentials: api.Credentials{},
		Hash:        hash,
	}

	// Encrypt the JSON data and write it to the writer
	decrypted, err := json.Marshal(cached)
	if err != nil {
		return err
	}

	return Encrypt(file, hardcodedSecret, decrypted)
}

// Invalidate removes the credentials file.
func (f *FileCache) Invalidate() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return os.Remove(f.FilePath)
}

// MarkSessionExpiryAlerted records that the session expiry warning was sent.
func (f *FileCache) MarkSessionExpiryAlerted() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	current, err := f.get()
	if err != nil {
		return err
	}
	current.SessionExpiryAlerted = true

	file, err := os.OpenFile(f.FilePath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0600)
	if err != nil {
		return err
	}
	defer file.Close()

	decrypted, err := json.Marshal(current)
	if err != nil {
		return err
	}
	return Encrypt(file, hardcodedSecret, decrypted)
}
