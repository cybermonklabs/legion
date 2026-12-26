# Discarded upload multipart reader

`artifact_upload_multipart_reader.go` derives its streaming reader, part scanner, boundary recognition and sticky-error handling from Go 1.27.3 `src/mime/multipart/multipart.go`.
`artifact_upload_multipart_header.go` derives its bounded MIME-header reader, line unfolding and validation from Go 1.27.3 `src/net/textproto/reader.go`.
The source is published at <https://go.googlesource.com/go/+/refs/tags/go1.27.3/src/mime/multipart/multipart.go> and <https://go.googlesource.com/go/+/refs/tags/go1.27.3/src/net/textproto/reader.go>.
The derived source retains the Go Authors' copyright notices and the full BSD-3-Clause terms in [artifact_upload_multipart_LICENSE](artifact_upload_multipart_LICENSE).

## Boundary

Only v1 upload repeats already observed in flight or left to their key after a refused run use this reader.
Normal uploads keep `http.Request.ParseMultipartForm(1 << 20)` and its standard file-memory, temporary-file and form limits.
The repeat reader has no writer, `ReadForm`, temporary-file machinery or retained file payload.
Its private reader and part types expose no reusable multipart API outside the upload implementation.

The generic keyed-request layer bounds original wire bytes to the route's 26 MiB limit, computes the original-body digest, applies the read deadline and drains any epilogue.
The upload reader retains form values for the shared v1 validation and first-value policy, and only the first file part's Content-Type for upload interpretation.
Header maps are released when the reader advances.
Each part's MIME headers have an 11 MiB accounted-memory limit, including distinct-key overhead rather than a raw header-wire-size limit.
This accepts headers that `ReadForm(1 << 20)` can accept but public `NextPart` rejects under its fixed 10 MiB bound.
The discarded-repeat path adds no form-part or file-header count limit and does not read or change GODEBUG.

The retained subset preserves the standard boundary scanner, LF compatibility, final-boundary handling, MIME-header syntax and unfolding, first duplicate values, public MIME canonicalization, filename normalization and quoted-printable decoding.
The header subset omits the standard library's private header-count setting and string interning cache.
Normal and repeat parsing share field validation, query-before-multipart `FormValue` precedence and API error mapping.
Actor evidence is returned separately from upload errors.
A complete, storable form can establish the actor even when query parsing or a later upload field fails.
An incomplete form, invalid actor, unstorable form, body-size failure or spool failure establishes no actor.
The normal handler retains its original error; the caller gate alone decides admission from independently established evidence.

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
