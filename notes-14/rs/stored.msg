feat(dispatch): read stored versions through the chosen codec

Each reader of a stored version outside the files that INFRA-7430 holds
now asks the `doctext.Codec` of its process. A version is served as the
text that was stored, with line feeds, and the places of its blocks in
that text. Before, a read wrote the version anew, so a text that another
writer made came back with other bytes.

Two texts of one document no longer count as two documents. A block is
dated by `pmdoc.BlockSum`, which does not depend on its writer, and an
approval carries over a difference of spelling alone.

A text that is refused and a text that nothing read are now told apart
everywhere. A missing answer goes up as an error, the document service
answers it with `ErrServiceUnavailable`, and nothing is stored.

Omp-Session: 01a2d4a7-0be4-7f1f-8d9e-f5616fe2b56b
Legion-Role: implementer
