fix(dispatch): a close finds the check whose text only got another spelling

The rule that keeps a block's date over another spelling compares the ids
of the blocks inside it. A close reads the Verification document from its
text, which carries no ids for paragraphs and quotes, so no check matched
and a check with a pass counted as one without a result. Such a block now
stands under its path, for the block of its type that the index holds in
its place. That also keeps the pass of a check inside a quote and of one
that cites a footnote.

One row of the close tests follows main's repair (#23414). The grader's
row without an answer names the author that its suggestion needs to count.

Omp-Session: 01a2d4a7-0be4-7f1f-8d9e-f5616fe2b56b
Legion-Role: implementer
