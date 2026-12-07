# The texts a scanned-text receipt hashes

Each run of `.github/scripts/check-pr-text.sh` that holds the pull request's whole text prints one `PR_TEXT_RECEIPT` line before it checks that text, and a run refused before then prints none; THE RECEIPT in that script says what the line holds and why.
Each `text-<case>.json` file here is one text such a line hashes, under `text` (a pull request's `title` and `body`), with the digest it must give, under `sha256`.
`.github/scripts/check-private-names.test.sh` runs the script over each file's text and holds its receipt to that digest; a reader of the receipts hashes the same texts and must give the same digests.

Each `sha256` was computed with `jq -cj '.text | [.title, (.body // "")]' <file> | sha256sum`, the bytes the script hashes (the encoding `json-array-utf8-v1`), under jaq 3.1.1 as `jq`; Python's `json.dumps([title, body or ""], ensure_ascii=False, separators=(",", ":"))`, encoded as UTF-8, gives the same bytes for every file, and the harness's run in CI holds the script to the same digests under the runner's jq.

- The Unicode text holds characters of two, three and four UTF-8 bytes, a quote and a backslash: the hashed bytes keep each character as its UTF-8 bytes, and escape only the quote and the backslash.

- The null body and the empty body give the same digest, since both hash as `[title, ""]`.

- The body that ends with a newline and the one that does not give different digests, since their bytes differ.
