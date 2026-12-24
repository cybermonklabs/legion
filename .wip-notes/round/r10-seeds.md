# Verification v12 seeds for c-list-api (architect, 2026-12-24T01:23Z; draft in review)

Each read through the page and the count, for a second reader who may not read project P (or the reservation), each with a control that fails:

1. The issue read's own parent and a citing issue's parent in P: no parent, no issue_key of P (control: answer the node read's or a row's parent/issue key without the reader's test).
2. Two moved documents of a readable project, each the list of its own issue, block links = its visible block + one block beside it: a block of P's document in the first, a block reserved for the first reader in the second; the visible block is drawn and counted as the whole answer less the withheld block draws it (one control each, on page and count).
3. A comment on a conversation file of no project tied only to the first reader (PartyClause): out for the second reader on page and count (controls: block kind alone, page; and count).
4. A block of a document of P that would take a footnote place (control: footnote for an unreadable document).
5. A finding of a lens of P (control: block kind alone).
6. A comment reserved for the first reader on a readable issue, whose block cites the issue read: page and count answer it to the first reader alone (controls: item project/party rule without its reservation, page; and count).
7. An issue of P read by the second reader: both routes answer an issue that does not exist (control: drop the project test from that issue read).
8. For each kind a page answers or names (a reply's parent of each kind, a block's owning document or item, the issue a node belongs to), one the second reader may not read by project or own reservation beside a readable row naming it (control: drop the access rule for one kind at a time).

Comparisons: the whole answer is the whole read at the same head less the rows, names and counts R8 withholds, plus rows the withholding alone draws.

Many of 1-7 exist already (TestReferencedByRouteNamesNoIssueItsReaderMayNotRead, the moved-document seeds, TestReferencedByFootnoteDocumentsLeaveOutAProjectTheReaderMayNotRead, TestEverySourceKindOfTheListAnswersTheAccessRule, TestReferencedByRouteAnswersEachSurfacesPages's reserved comment). Your task names which ones you add; report which existing test covers each of the others.
