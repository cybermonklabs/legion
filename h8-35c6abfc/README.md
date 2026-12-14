# H8: corrected capture and generated fixtures at 35c6abfc

The run records the 14 corrected-reference capture rows at `38030052`, using the candidate's capture harness, then generates fixtures at `35c6abfc` and tests four Go packages in sequence.
`manifest.json` pins every output and the archive's generation and digest; the archive link is in the issue's Dispatch record.

The capture command, pmdoc and mdengine generation, and their generator checks exited 0.
The Go runs for pmdoc, refs, mdengine and docs all exited 1.
This is diagnostic evidence, not a package pass or a timing pass.

The generated capture keeps the base `1df7a8a2` and 436 of 450 rows unchanged.
Exactly 14 rows change: the seven corrected corpus documents and their seven browser-update rows, each marked `corrected-reference` and `captured_at=38030052`.
No row is added or removed.
The fixtures change those seven documents alone; the display fixture adds the new list-after-code case.

The later `f33fb75c` writer fix is not in this run.
Its footnote-definition failure and the missing exact-Go-byte decode answers require targeted verification at that later candidate.
The predecessor's CI leg 4 independently fails the same seven unrelated capture cells, ParseForWrite and ParseWritten controls, and three refs tests, then times out at 20 minutes.
It does not prove the later tests that it never reached.
