# Classification fixtures

The [Go classifier replay](../../../daemon/internal/classify/fixtures_test.go) compares the recorded outputs for `classifySettlement`, `compareAttemptSets`, and `effectiveOutcome` byte for byte. For `effectiveOutcome`, it checks only the `failing` field. The `reduceDispatchEvent` and `reduceGithubEvent` directories hold historical TypeScript reducer records; the Go test does not replay them.

A record is one JSON object with `fn`, `input` and `output`, in the directory named for its `fn`.

Records change only by hand. A record's bytes are its canonical JSON (keys sorted, no whitespace, no trailing newline), which `jq -cjS . <record>` prints. Its file name is the SHA-256 of its input's canonical JSON, which `jq -cjS .input <record> | sha256sum` prints.
