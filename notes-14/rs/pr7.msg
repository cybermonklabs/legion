fix(dispatch): answer the review of the seam for Markdown

ReadPiece adds only the outside footnotes that the piece names. For a stored
text it finds them in every spelling, and keeps a reference whose label holds
Markdown syntax. Starts is right for a block out of a refused container and for
a table right behind a paragraph. Links is set for a definition at any depth. A
refused stored text whose links would copy more addresses than a document may
hold keeps its lists alone. An empty paragraph that is written alone keeps its
offset, one between two lists may hold a hard break, and an absent block in
Before is refused.

`config check` refuses DISPATCH_EDITOR_CODE=on, as the server does. The API
takes the codec from its document service, so no constructor can forget it.

Omp-Session: 01a2d4a7-0be4-7f1f-8d9e-f5616fe2b56b
Legion-Role: implementer
