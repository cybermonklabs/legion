feat(dispatch): give the programs and test hooks their caller's codec

dispatch-seed, the evaluation's seed and grader, and load-card-corpus
parsed and wrote documents with pmdoc directly, so they would have gone
on with the Go code after the switch. Each now takes one doctext.Codec:
dispatch-seed makes it once, load-card-corpus takes the one that
DISPATCH_EDITOR_CODE chooses, and the evaluation's functions take it as
a parameter. The test hooks of docs read with the codec of their service
or of their caller. Their rows leave the inventory of direct calls.

A grade or a load ends with the error of a codec that gives no answer.
Before, a text that nothing answered for would have counted as one that
does not parse.

The grader takes the places of a document's blocks in its stored text,
so it no longer needs that text to be this build's own rendering.

doctext.ReadSent and doctext.WriteDocument read and write one whole
document, for the callers that do both.

The architecture notes of the packages that took a codec name their
edge to doctext, and the inventory lists the call that main brought.

Omp-Session: 01a2d4a7-0be4-7f1f-8d9e-f5616fe2b56b
Legion-Role: implementer
