# AGENTS.md

## Working with the maintainer

- **The maintainer reviews and commits.** Never commit. Deliver one reviewable change at
  a time (a feature, a fix, a refactor step), then stop and hand it over.
- **At every handoff, give a review order**: the changed files in the order that makes the
  change easiest to follow (contracts and protos first, then the code producing data, then
  its consumers, then tests and docs), with one line per file.
- **Ask before design decisions** that are the maintainer's to make (CLI shape, protocol,
  storage, what to build next); explain the options and trade-offs first, with real-life
  analogies when the concept is unfamiliar (e.g. leases as DHCP leases).

## Commit messages

[Conventional Commits](https://www.conventionalcommits.org/), one commit per change:

```text
feat(api): a simple message a that the API has changed but is not breaking

A single, small paragraph, that describe the changes.
```

- **Type**: `feat` (new behaviour), `fix` (a bug), `refactor` (no behaviour change),
  `perf`, `test` (tests only), `docs` (docs only), `ci` (workflows), `chore` (build,
  dependencies, tooling, generated code). The WIP tag of the item usually gives it.
- **Scope**: the parent directory touched; `all`
  when every module is. Omit it only when nothing narrower fits.
- **Breaking**: `!` before the colon (`feat(agent)!: ...`) when flags, protos, stored
  data or behaviour change incompatibly, and a `BREAKING CHANGE:` footer saying what to
  do instead. Pre-MVP this informs; it does not hold a change back.
- **Subject**: imperative, lowercase, no final period, at most 72 characters; what the
  change does for a user or operator, not which files moved.
- **Body**, after a blank line, wrapped at 72 columns at word boundaries (never
  mid-sentence on a short line): why the change was needed, then what it does, in
  prose; mechanisms only where the diff does not make them plain. Code identifiers,
  flags and paths in backticks.
- Only the message: no preamble, no notes about how it was written, no trailers unless
  asked.

## Comments

- **Recall context consiely.** Say what a block does and why, recalling the context it runs in (what
  happens in real usage); not how, which the code says.
- **Mark the major steps** of long functions (commands, loops) with a short label and a
  sentence. **No numbered
  steps.**
- Helper function comments: one line or two.

## Tests

- **Each test reads as a story:**

  ```go
  // Context: an operator revokes a leaked token.
  func TestRevoke(t *testing.T) {
  	t.Parallel()
  	// Arrange: a token.
  	...
  	// Act: revoke it.
  	...
  	// Assert: refused from now on, gone from the list.
  	...
  }
  ```

  - `Context:` in the doc comment: when this happens in real usage, in one line (no
    mechanism, so it does not go stale).
  - `Arrange:`, `Act:`, `Assert:` comments inside, each saying what, not how. A test with
    two phases repeats `Act:`/`Assert:` rather than splitting.
  - Test names state the behaviour: `TestStreamDropKeepsAssignmentAndResumes`.

- Helpers get concise doc comments (one line), constants say what they stand for.

## Checks before handing over

```shell
go fix ./...   # after coding: newer Go idioms
golangci-lint run ./...   # in each module: agent, common, signaling, fleet, e2e (--build-tags=namespace)
make unit
```

`//nolint` only with a reason, e.g. `//nolint:ireturn // Generated clients are interfaces.`

## Integration test

If any API change are involved in the changes, ask the user for a session token to use for the integration test. You can also suggest an HAR to help with API changes.

Interesting HAR are:

- Login flow.
- Landing on a channel page with a stream.
