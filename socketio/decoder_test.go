package socketio_test

import (
	"testing"

	"github.com/Darkness4/withny-dl/socketio"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Context: the server kicks the client from a namespace.
func TestUnmarshalV4AcceptsPacketsWithoutPayload(t *testing.T) {
	t.Parallel()
	for _, packet := range []string{"41/channels,", "41/channels", "41", "451"} {
		t.Run(packet, func(t *testing.T) {
			t.Parallel()
			// Act: decode the packet.
			msg, err := socketio.UnmarshalV4([]byte(packet))

			// Assert: decoded, with nothing in it.
			require.NoError(t, err)
			assert.Empty(t, msg.Payload)
		})
	}
}
