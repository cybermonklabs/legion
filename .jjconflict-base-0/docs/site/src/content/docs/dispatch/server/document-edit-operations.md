---
title: Document edit operations
---
## Document edit operations

An `insert` or `move` quote anchor names a place rather than text to change, so it need not match a link's URL or title or pass the span-crossing checks for replacement text.
An inline replacement whose `find` spells or crosses the markup of bold or italic text, and that leaves that text ending or starting with a space beside replacement text that cannot join the same span, is refused.
A replacement or deletion that spells a link it removes whole must match the stored URL and title, or it could remove a link another writer changed.
A `find` that writes the link's address bare may not be compared with the stored URL, so read the block again and guard the edit with that read's token before you remove such a link.
Compare a token in `unguarded_blocks` with the one that your own read listed, and never copy it into the guard unread: where they differ, or your own read with `?blocks=true` listed none, the block may have changed, been added or had no id yet at your read, so read the document again before you remove it.
In a successful answer the token is from before your edit: a difference there means that the block changed since your read, and your edit may have replaced that change.
A replacement or deletion cannot cut an address shown as its own link text (a bare URL, an autolink, a `www.` link or an email address), because the remaining link could show one address and open another.
Edit member validation must inspect the raw JSON because decoding into string fields cannot distinguish an omitted `with` from `with: ""`, or retain unknown members.
Use `replace` for inline continuation; `insert` places blocks rather than continuing the anchor's text.
Keep the weight of an element that costs more memory than an inline node above one toward the element cap (`pmdoc.MaxDocumentElements`, with the weights in `pmdoc/elements.go`), because lower weights can admit documents that exceed the 256 MiB per-request memory bound.
An emptied list, list item or quote that no operation names needs no separate guard once its contents are covered, because only its wrapper attributes remain.
Where an attribute declares the block types that it may point at, the server checks the target of each pointer that a structured write adds: this write, or the last settled version of another document, must hold the block, its type must be one that the attribute allows, and it must stand where the pointer may reach.
It does not check a browser edit, so a stored document can hold a pointer that breaks these rules, and a reader must test the target's type.

## Incremental block rendering

A resident room renders changed top-level blocks against the document's footnote-label set and remaining table-span budget.
Changing list markers can also render kept lists whose marker changes.
Moving a leading U+FEFF into or out of the first position renders that block again.
Changing a footnote definition's text, adding or removing a definition that repeats an existing label in the same spelling, and deleting a table that charged span cells do not require a whole render.

The layout records definition labels in two forms: the node's label and the exact spelling of its rendered definition.
A label added to or removed from either set requires a whole render.
Two spellings that the parser folds to one label make the layout nonincremental.

The layout checks verbatim writers against a parse of their own rendering at their document position, with the document's source-spelled labels and the next nonempty block.
A writer is flagged when that parse refuses, does not read the block back as written, or changes the following block's reading.
An edit that changes the following block checks the predecessor again.
Unclosed first front matter and later front-matter nodes cannot pass this block-local check.
A browser splice records these flags; an agent splice declines a document holding one.
The flags are not a read-back admission: an unmarked block can still contain syntax that the whole parser refuses.
The existing whole-document write and stored-version verdicts remain authoritative.
