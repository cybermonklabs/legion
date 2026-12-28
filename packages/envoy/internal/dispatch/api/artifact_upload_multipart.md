# Discarded upload multipart reader

`artifact_upload_multipart_reader.go` derives its streaming reader, part scanner, boundary recognition and sticky-error handling from Go 1.27.3 `src/mime/multipart/multipart.go`.
`artifact_upload_multipart_header.go` derives its bounded MIME-header reader, line unfolding and validation from Go 1.27.3 `src/net/textproto/reader.go`.
The source is published at <https://go.googlesource.com/go/+/refs/tags/go1.27.3/src/mime/multipart/multipart.go> and <https://go.googlesource.com/go/+/refs/tags/go1.27.3/src/net/textproto/reader.go>.
The derived source retains the Go Authors' copyright notices and the full BSD-3-Clause terms in [artifact_upload_multipart_LICENSE](artifact_upload_multipart_LICENSE).

## Boundary

Only v1 upload repeats already observed in flight or left to their key after a refused run use this reader.
Normal uploads keep `http.Request.ParseMultipartForm(1 << 20)` and its standard file-memory, temporary-file and form limits.
The repeat reader has no writer, temporary-file machinery or retained file payload.
Its private reader and part types expose no reusable multipart API outside the upload implementation.

The generic keyed-request layer bounds original wire bytes to the route's 26 MiB limit, computes the original-body digest, applies the read deadline and drains any epilogue.
The upload reader validates every named non-file text value while retaining only the first selected `actor` value and the earliest text refusal in the normal parser's sorted-field, per-field value order.
Header maps are released when the reader advances.
Unnamed parts advance with the normal parser's skipped-part semantics, including ignored decoder errors while discarding them.
Ordinary `ReadForm(1 << 20)` byte accounting governs admission: an 11 MiB aggregate memory budget, a 1 MiB in-memory file budget, distinct-key and per-value overheads, cumulative file-header sizes after quoted-printable transfer-header removal, remaining memory passed into later part headers, and fitting-versus-spilling decoded file effects.
Only the first value of each canonical header key is retained in the observer's header map, including an empty value; every duplicate is still validated and charged to the text budget.
Each inspection drives one real `multipart.Reader.ReadForm(math.MaxInt64)` over a metadata-only stream with empty payloads and every actual unfolded header entry, synchronized synchronously through `iter.Pull` at each validated header and completed header block.
That standard parser applies the process's effective part-count and header-count settings directly without parsing or mutating `GODEBUG`, importing runtime internals or substituting fixed defaults; call-stack-conditioned bisect settings keep standard Go behavior.
Earlier ordinary syntax, decoding or byte failures stop and join the count parser before returning; retained metadata stays bounded by ordinary eligibility and the existing wire and deadline limits.
The count parser receives its final delimiter only after the scanner recognizes the original final boundary; input that ends inside a part's headers ends the form as the standard parser ends it, with the earlier complete parts kept.
Unlike Go's `stickyErrorReader`, this reader defers an exact `io.EOF` returned with positive data until the next read, without reading the source again.
This matches fresh keyed parsing through `bytes.Reader` or a file reader at exact-buffer unterminated headers; non-EOF errors keep their original timing.

The retained subset preserves the standard boundary scanner, LF compatibility, final-boundary handling, MIME-header syntax and unfolding, first duplicate values, public MIME canonicalization, filename normalization and quoted-printable decoding.
The header subset omits the standard library's string interning cache and delegates count policy to the real standard parser.
Normal and repeat parsing share complete request Content-Type validation, text validation, the actor field's JSON validation, query-before-multipart `FormValue` precedence and API error mapping.
The caller gate and both readers consume one complete Content-Type classification, including any refusal.
Invalid media types or parameters and unsupported types receive the ordinary artifact-input refusal before form parsing or actor establishment.
The discarded reader uses the shared parser's parameters and preserves the standard parser's distinct missing-boundary and empty-boundary errors before query errors.
A query error or a later upload-semantic error does not unmake an actor that a complete, storable form establishes.
An ordinary parse failure, an invalid actor, unstorable form text or a normal upload's spool failure establishes no actor, and an unestablished actor receives no kept or recovered success.
Multipart parse failures precede text refusals even when an invalid text field arrived before the malformed part.

## Updating

Whenever the Go toolchain changes, compare the pinned Go 1.27.3 versions of both source files with the new toolchain before changing this subset.
Review Go security fixes to MIME header parsing, line unfolding, multipart boundary recognition and quoted-printable decoding even when the toolchain version does not change.
Apply relevant fixes to both derived files and update the source version and comparison record here.
The folded-line budget retains Go 1.27.3's subtraction of the first line before its continuation-length checks.
Compare that arithmetic with upstream rather than changing it independently.
Keep differential cases for large headers between 10 and 11 MiB, folded headers, duplicate fields, empty filenames, quoted-printable values, LF-only bodies, preambles, epilogues, malformed boundaries, truncation, actor-after-file and query actor masking.
Check the normal upload path and a discarded repeat's temporary-file, allocation, digest, deadline and `Expect: 100-continue` behaviour in the same change.

## Binary notice

Binary redistributions containing this derived reader must reproduce [artifact_upload_multipart_LICENSE](artifact_upload_multipart_LICENSE) with their distributed third-party notices.
The Envoy image's notice is `/usr/share/doc/legion/THIRD_PARTY_NOTICES`.
Each such notice names Go 1.27.3 `mime/multipart` and `net/textproto` and keeps the 2010 source copyright, which the Go runtime's own 2009 license section does not carry.
