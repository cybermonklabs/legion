# Independent canonical controls

These fixed vectors were generated for the four contract-v4 controls, which contract v8 retains unchanged.
The current producer and consumer use the exact contract v8; the provenance and oracle bytes below are historical and unchanged.
They use synthetic context, never an API body, credential or private writer setting.
The canonical bytes and SHA-256 were produced with cyberphone's Go RFC 8785 reference, not with `recorder.cjs` or the reading.
The reference commit is `32a48195b9b20fe67b1795e39e4509f14d860b45` (`v0.0.0-20261011152517-32a48195b9b2`), read from the reference repository on 2026-12-06.
Its import is `github.com/cyberphone/json-canonicalization/go/src/webpki.org/jsoncanonicalizer`.

Each `.input.json` holds the complete fixed input, including `written_at`.
Each `.canonical.json` holds the exact canonical logical bytes, with no final newline.
Each `.sha256` holds the lowercase SHA-256 of those bytes followed by a newline.
All INT64 fields are decimal strings, all timestamps already have six fractional digits, nullable columns are explicit null, and prior arrays are already sorted by observation id's UTF-8 bytes.
Only `written_at` is removed before the reference canonicalizes a logical observation.
The nested matrix exercises Unicode, UTF-16 property ordering and number serialization.

| Contract control | Vector files | Command used to produce their canonical bytes and hashes |
| --- | --- | --- |
| Equal logical rows, different write times | `equal-written-at-a.*`, `equal-written-at-b.*` | The batch command below, entries `equal-written-at-a` and `equal-written-at-b` |
| Changed prior field under one id | `changed-prior.*` | The batch command below, entry `changed-prior` (status 201 instead of 200) |
| Valid close over a known prior array | `prior-array.*`, `valid-close.*` | The batch command below, entries `prior-array` and `valid-close` |
| Prior array changed without updating its close | `mutated-prior-array.*`, unchanged `valid-close.*` | The batch command below, entry `mutated-prior-array` |

The batch was run once from a scratch Go module under `$TMPDIR`:

```sh
cd "$scratch"
go mod init api-record-oracle
go get github.com/cyberphone/json-canonicalization/go/src/webpki.org/jsoncanonicalizer@32a48195b9b20fe67b1795e39e4509f14d860b45
go run . "$workspace/.github/actions/api-record/testdata/canonical"
```

The fixture construction in that run was independent of the recorder: it populated the contract's full column table, made one open/start/response array, independently canonicalized and hashed that array for the close, then made the write-time and status mutations.
To reproduce the canonical outputs from the frozen inputs, save this program as `oracle.go` in a scratch module with that same pinned dependency, and run the same `go run . <canonical-directory>` batch command.
It recomputes the prior digest before accepting the fixed close, so reproducing the close does not merely trust its digest field.

```go
package main

import (
    "crypto/sha256"
    "encoding/json"
    "fmt"
    "os"
    "path/filepath"
    jcs "github.com/cyberphone/json-canonicalization/go/src/webpki.org/jsoncanonicalizer"
)

func must(err error) { if err != nil { panic(err) } }
func logical(v any) any {
    switch x := v.(type) {
    case []any:
        for i := range x { x[i] = logical(x[i]) }
    case map[string]any:
        delete(x, "written_at")
    }
    return v
}
func canonical(v any) []byte {
    b, err := json.Marshal(v); must(err)
    b, err = jcs.Transform(b); must(err)
    return b
}
func read(dir, name string) any {
    b, err := os.ReadFile(filepath.Join(dir, name+".input.json")); must(err)
    var v any
    must(json.Unmarshal(b, &v))
    return logical(v)
}
func main() {
    dir := os.Args[1]
    priorHash := fmt.Sprintf("%x", sha256.Sum256(canonical(read(dir, "prior-array"))))
    close := read(dir, "valid-close").(map[string]any)
    if close["summary"].(map[string]any)["observation_digest"] != priorHash {
        panic("fixed close does not cover the fixed prior array")
    }
    names := []string{"equal-written-at-a", "equal-written-at-b", "changed-prior", "prior-array", "valid-close", "mutated-prior-array"}
    for _, name := range names {
        b := canonical(read(dir, name))
        must(os.WriteFile(filepath.Join(dir, name+".canonical.json"), b, 0600))
        h := fmt.Sprintf("%x\n", sha256.Sum256(b))
        must(os.WriteFile(filepath.Join(dir, name+".sha256"), []byte(h), 0600))
        fmt.Printf("%s %s", name, h)
    }
}
```

The observed hashes were:

```text
equal-written-at-a 36601badd5f2e59ba5a254b5848909e378ca549bc5c7f552026f2a2085492067
equal-written-at-b 36601badd5f2e59ba5a254b5848909e378ca549bc5c7f552026f2a2085492067
changed-prior a6820a1db545991e2e9f2bd4fc56bacde872f6018b3ffc3e256d26842574593f
prior-array 4bd0fdeb27882c804f9630eaaca0e7a456131779a5282d689f69b76bdee728da
valid-close 192babf842856f2cf2b9ee051807b318e3ec8af5201a8627ec3efc886446fa17
mutated-prior-array d83fc7233787dd18cbd71f83646956cf21eac64efdbdc1485233a23f6d6f1104
```

## ASCII-only listener control

`ascii-prior-array.*` is an additional array for the listener's `jq` digest check.
It has the same three observations and ordering as `prior-array`, with every matrix replaced by `{"arch":"x64","index":1,"enabled":true,"empty":null}`.
Its strings contain only printable ASCII and its JSON numbers are small integers.
The pinned Go reference produced its canonical bytes and hash in a separately authorized second invocation:

```sh
cd "$scratch"
go run ascii.go "$workspace/.github/actions/api-record/testdata/canonical"
```

That invocation printed:

```text
ascii-prior-array cde8b7da6a6d94bb498d92700697e65535f142e7e12af98ddc95710ac1a078cb
```

The `ascii.go` program was:

```go
package main
import (
    "crypto/sha256"
    "encoding/json"
    "fmt"
    "os"
    "path/filepath"
    jcs "github.com/cyberphone/json-canonicalization/go/src/webpki.org/jsoncanonicalizer"
)
func main() {
    must := func(err error) { if err != nil { panic(err) } }
    dir := os.Args[1]
    data, err := os.ReadFile(filepath.Join(dir, "prior-array.input.json")); must(err)
    var input []map[string]any
    must(json.Unmarshal(data, &input))
    for _, row := range input {
        row["matrix"] = map[string]any{"arch":"x64", "index":1, "enabled":true, "empty":nil}
    }
    raw, err := json.MarshalIndent(input, "", "  "); must(err)
    must(os.WriteFile(filepath.Join(dir, "ascii-prior-array.input.json"), append(raw, '\n'), 0600))
    for _, row := range input { delete(row, "written_at") }
    raw, err = json.Marshal(input); must(err)
    canonical, err := jcs.Transform(raw); must(err)
    must(os.WriteFile(filepath.Join(dir, "ascii-prior-array.canonical.json"), canonical, 0600))
    digest := fmt.Sprintf("%x\n", sha256.Sum256(canonical))
    must(os.WriteFile(filepath.Join(dir, "ascii-prior-array.sha256"), []byte(digest), 0600))
    fmt.Printf("ascii-prior-array %s", digest)
}
```

## Job-log timestamp and prefix controls

Contract v8 names GitHub's log-line timestamp and prefix as transport metadata, never logical content.
`equal-log-prefix-a.line` and `equal-log-prefix-b.line` are two job-log lines that carry the two equal vectors above; the repository ignores `*.log`, so they end in `.line`.
Line a is a GitHub timestamp, then `api-record: ` and the exact bytes of `equal-written-at-a.canonical.json`.
Line b is another timestamp and a step's unfinished plain output before `api-record: `, then the exact bytes of `equal-written-at-b.canonical.json`.
Each ends in one newline.
They are byte concatenations of the frozen canonical files, made once with no JSON tool, so they add no oracle of their own:

```sh
{ printf '%s' '2026-12-06T10:00:00.1234567Z api-record: '; cat equal-written-at-a.canonical.json; printf '\n'; } > equal-log-prefix-a.line
{ printf '%s' '2026-12-06T10:00:07.0000001Z proof-plain: unfinished first part api-record: '; cat equal-written-at-b.canonical.json; printf '\n'; } > equal-log-prefix-b.line
```

A reader takes each record from the first `api-record: ` on its line.
Both payloads must give the canonical bytes and SHA-256 of `equal-written-at-a`, `36601badd5f2e59ba5a254b5848909e378ca549bc5c7f552026f2a2085492067`, although the two lines differ.
