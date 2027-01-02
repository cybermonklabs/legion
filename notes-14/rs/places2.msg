fix(dispatch): a check whose text only got another spelling keeps its pass at a close

The commit before this one does not repair what it says. A close reads the
Verification document from its text, and that reading gives each paragraph
and quote a new random id, so naming the blocks without an id changed
nothing. The rule now takes an untyped block of such a reading for the one
of its type that the index holds in its place, and the helpers of the
commit before go.

Omp-Session: 01a2d4a7-0be4-7f1f-8d9e-f5616fe2b56b
Legion-Role: implementer
