---
title: Document edit operations
---
## Document edit operations

An `insert` or `move` quote anchor names a place rather than text to change, so it need not match a link's URL or title or pass the span-crossing checks for replacement text.
An inline replacement that leaves bold or italic text ending or starting with a space beside replacement text that cannot join the same span is refused because Markdown cannot write the span's delimiters at that space.
A replacement or deletion that spells a link it removes whole must match the stored URL and title, or it could remove a link another writer changed.
Compare a token in `unguarded_blocks` with the one that your own read listed, and never copy it into the guard unread: where they differ, or your read listed none, another writer changed or added the block, so read the document again before you remove it.
A replacement or deletion cannot cut an address shown as its own link text, because the remaining link could show one address and open another.
Edit member validation must inspect the raw JSON because decoding into string fields cannot distinguish an omitted `with` from `with: ""`, or retain unknown members.
Use `replace` for inline continuation; `insert` places blocks rather than continuing the anchor's text.
An emptied list, list item or quote needs no separate guard once its contents are covered, because only its wrapper attributes remain.
The server checks the type of a pointer's target on a structured write, not on a browser edit, so a stored document can hold a pointer to a block of another type, and a reader must test the type.
