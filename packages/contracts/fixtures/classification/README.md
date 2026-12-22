# Classification fixtures

The Go classifier replay (`packages/daemon/internal/classify/fixtures_test.go`) replays every record here byte-exactly but those of `reduceGithubEvent`: the shipped GitHub reducer's recorded answer is a fix-attempt count, which no daemon counts any more. A record is one JSON object with `fn`, `input` and `output`, in the directory named for its `fn`.

Records change only by hand. A record's bytes are its canonical JSON (keys sorted, no whitespace, no trailing newline), which `jq -cjS . <record>` prints. Its file name is the SHA-256 of its input's canonical JSON, which `jq -cjS .input <record> | sha256sum` prints.
