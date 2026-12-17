---
title: Documents
description: Specs and other documents, versions, deleting, edits that could not be sent, margin comments, suggestions, ask blocks, approvals, block links, and search.
sidebar:
  order: 3
---

Every issue has one main document, its **spec**, on the Spec tab. An issue can hold other documents
too, listed on its Artifacts tab, and a project can hold documents that belong to no single issue,
on the project's Documents tab. All of them work the same way.

![An issue's Spec tab, with the document in the middle and comment threads in the margin](/legion/media/dispatch/issue-spec.png)

## Editing

A document is live: you and everyone else with it open edit the same text at the same time, and
see each other's changes as they happen. There is no save button. Dispatch saves what you type as
you go.

A dot at the end of the tab row shows the document's connection: connecting, connected, offline,
or failed. Point at it to read which. A document left open stays connected while nobody types in
it: the page renews its presence every 15 to 18 seconds and Dispatch answers each renewal (a page
that can only read gets an empty answer, since it cannot change who is shown present), so neither
the page nor a proxy in front of Dispatch takes the quiet connection for a dead one.

A list item in a priority description can start with a heading, also a heading that holds a line
break. When Dispatch saves the description, the heading stays in its item.

## Tab and Shift+Tab

If the reference picker shows a highlighted result, `Tab` and `Shift+Tab` insert that result.

Put the caret in a list item's paragraph, or select text that includes list items.
You can select items across nested lists or separate lists, including with `Ctrl+A` (`Command+A` on a Mac).
Each selected item moves one level where it can, and its children move with it.
An empty item is included if the selection starts or ends inside it.
Text outside the list items stays unchanged.
`Tab` moves the items under the item above them unless the move would exceed the document's nesting limit.
`Shift+Tab` moves nested items out one level, just after their parent item.
Later siblings stay at their original depth, now under the last item moved out, so the text stays in order.
Other blocks that follow the nested list keep their indent and follow the moved items.

Bullet and numbered items keep their text and formatting.
Numbered lists count on without gaps.
A numbered sublist created by `Tab` or `Shift+Tab` starts at 1.
If the item above ends in a sublist of the same kind, `Tab` adds the moved items to that sublist.

`Tab` leaves the first item of a list in place but can indent the items selected after it.
`Shift+Tab` leaves top-level items in place but can outdent selected nested items.
If no item can move, the text, the focus and the caret stay in place.
Decision options stay flat.
In a table, the keys move to the next or previous cell when there is one.
In a heading, quoted paragraph, code block or other paragraph outside a list item, the keys move focus without changing the text.

In the document editor, Redo of a list key restores the caret to where the key left it.
This applies to `Tab`, `Shift+Tab`, `Enter` in an item, and `Backspace` at its start in bullet, numbered and task lists.
An Undo after that Redo puts the caret where the first Undo put it.

The same list keys work in a priority description, an issue's Conversation row, and every writing box.
In a textarea, put the caret on a line of a bullet, numbered or task item's own paragraph, its marker line or a line that continues that paragraph, to move that item.
On a line of two markers, such as `- - Bravo`, a caret past the start of the second marker moves the inner item, as in a document.
Words typed, pasted, dropped or written with an input method at the start of the first item's words there, right before the second marker, go on the first item's own line, and the second marker moves to a line of its own under them, after a blank line where Markdown would otherwise not read it as an item, as in a document.
Spaces at the start of words put in there, or typed alone there, add nothing, as in a document, so the items under the line stay where they are; empty lines before pasted or dropped words are left out, as a document leaves them out.
A line of only list markers right under an item's words, such as `+` or `- -` under the words of `- Alpha`, holds empty items of that item, each in the one before, as `Tab` leaves them there, where Markdown, reading that line alone at the start of a block, reads a chain of items that ends in an empty item and holds no other block.
Under the words, Markdown reads those markers as more of the item's words, or a lone `-` as a heading underline; the keys act on those empty items, and an item written further in under them stands in the last one.
A line that Markdown reads otherwise even alone, such as a thematic break (`- - -` or `* * *`) or code after a marker and five spaces, stays as Markdown reads it.
With the caret before an item's words on its marker line, such as at the line's start or in the indent, quote prefix, marker or task box, a key that moves that item leaves the caret at the start of those words, so the words you type next go into the item; where the key moves nothing, the caret stays where it was.
Where those words start with bold, italic, strikethrough, a link written `[words](address)` or a reference link written `[words][label]`, that caret goes inside that formatting, so the words you type take it, as in a document; before inline code, an autolink, a bare web address, or a reference link written `[words][]` or `[words]` it stays outside.
An end of a selection before an item's words on its marker line moves to the start of those words in the same way, so typing over the selection keeps the marker.
In an empty item with no task box, the spaces after its marker hold no words, so a caret or end of a selection there goes one column past the marker, where its words start.
Where a pasted or dropped tab follows the marker of such an item, a key that moves the item replaces it with one space and leaves the caret past it; a key that moves nothing keeps the tab and the caret where they were.
Any other caret, or end of a selection, stays where you put it, moved only with the text the key changes, such as the indent it adds or removes: at the start of an item's words before its formatting, inside formatting, or inside a construct the keys keep whole.
An end of a selection inside a picture, an HTML tag, an autolink, a bare web address, a reference link written `[words][]` or `[words]`, a character reference such as `&amp;`, an escape, or a code span whose split would change its code counts as standing at the nearer edge of it, before it when both edges are as near, for deciding which items move, as each key keeps such a construct whole.
With a selection, each item the selection touches moves as it does in a document.
A selection touches an item when it holds part of the item's words.
An end of a selection in an item's marker, task box, quote prefix or indent before its marker counts as the start of that item's words.
An end of a selection inside the delimiters of formatting, such as the `**` of bold or a link's `](address)`, counts as the edge of the formatted words on that side, as a document has no place there.
A selection of only a marker moves that item as the caret there does.
An item with no words counts when the selection reaches the place after its marker and task box, including from the start of its line.
An item and its descendants move together.
`Shift+Tab` also changes the indentation and numbers of later siblings to keep them as its children, and puts the parent item's later blocks, such as another sublist or a paragraph, in the moved item: each of their lines moves as far as the moved item's content column stands from the parent item's, so the blocks keep their place in the moved item.
`Shift+Tab` adds no blank line before those children or before the line it leaves.
A line of only list markers right under the moved item's words stays as its empty items, even where Markdown reads the words above as a heading or the markers as more words.
Where the plain move would turn an item into words, such as the child `- 2. x` under the moved item's words, or a line of markers after a paragraph outside a list, `Shift+Tab` changes nothing.
When the moved item's marker shared its line with its parent's, as Bravo's in `- - Bravo`, that line keeps the markers before Bravo's, with the parent's last, such as `- -` from `- - - Bravo`.
Without a task box, an empty item's content column is one column past its marker, however many spaces or tabs follow the marker.
When a textarea's newline key leaves words on the new marker's line, it writes that marker's padding as spaces to keep the split item's parsed content column, never as a tab; the original marker keeps its spelling.
A numbered marker that gains a digit takes one fewer padding space, with a minimum of one.
When the new marker's line holds no words, it takes one space, even where its paragraph continues below.
A new empty task is written as its box and one space, whatever spaces or tabs followed the split task's box, including the empty task left above when the newline key splits at the start of task words.
Lifting an existing empty last task out of a sublist instead keeps the spaces or tabs after its box, which becomes unchecked; if nothing follows the box, it gets one space.
Later blocks move by the difference between the new and old content columns, including left when the empty new marker's padding is narrower.
Existing blanks after the caret stay where they widen the parsed padding without opening code; blanks that would open code go. After a task box they stay as words.
`Tab`, `Shift+Tab` and a textarea's newline key move a line of only spaces or tabs inside a code block, or inside an HTML block that a blank line does not end, such as `<pre>`, `<script>` or a comment, with that block; such a line anywhere else does not move, such as one that ends a `<div>` block.
Three kinds of moved line keep every character past the column where their block's content starts, a tab included: every line of indented code, past four columns beyond the content column of the item that holds it; each line of fenced code after its opening fence, up to but not including its closing fence, past the column of the opening fence; and each line of an HTML block after its first, past the content column of the item that holds it.
Only the columns up to that column change, written as spaces at their new place, and a tab that the column cuts through keeps its columns past it as spaces.
Every other moved line, an opening or closing fence, an HTML block's first line, a paragraph line and an item's marker line among them, gets its whole indent written as spaces at its old column plus the move, as Markdown reads only the columns of those spaces and tabs.
On each moved line, the columns after each list marker and quote `>` up to the next marker or quote, or to where the block's content starts on that line, become spaces of their old width.
This includes code and HTML that began on an earlier line.
A tab cut by a boundary keeps its remaining columns as spaces too; every byte past the last boundary, including a tab after a task box, stays as written.
On a moved line with nothing after a list marker, the key writes one space after it, replacing tabs too; on an empty quote line, the whitespace after the `>` becomes spaces of its old width.
Inside code or HTML, a quoted line's whitespace past the content boundary is the block's text and stays as written.
A line whose column, marker and words the key does not change is not moved and keeps every byte, tabs included, whether or not its item is empty.
The keys read these boundaries from the whole box's Markdown, so a `>` that belongs to paragraph text is not treated as a quote marker, and its following tab stays literal.
Missing quote markers on a lazy continuation do not turn its literal text into a new prefix.
When the moved item is empty, Markdown would end it at a blank line, so Dispatch removes the blank lines between it and the first later sibling it takes in, or, where no later siblings follow it, the parent item's later blocks: they start on the line under its marker, and a paragraph there reads as the item's words.
A task box alone on the moved item's marker line keeps those blank lines, because Markdown reads the box as words and does not end the item there; a sibling or a paragraph after them stays in the task.
The newline key, `Tab` and `Shift+Tab` add a space after a task box where none follows it and they leave the caret there.
Words typed there belong to the task.
When `Tab` puts an item into an empty item that Markdown would end at a blank line, Dispatch removes the blank lines between the two, so the moved item lands in the empty item.
The keys change only the lines of the items and blocks they move and the blank lines named above: no other line moves to keep its place.
Before it writes, the box reads the result back, tables included, the same way it reads the text it plans the move in.
Where a block outside the moved items would then stand in another item, read as another kind of block or with other words, or the moved items would not read as those items at their new place, the key changes nothing.
So `Tab` changes nothing on the empty item of `- a`, `-`, an empty line and `  - x`, as `x`, an item of the outer list written two spaces in, would go into `a`, and nothing where an indented code block after the list would go into the item before it.
An empty marker line whose first paragraph, task's words or first list item can go on that line keeps that join when it moves.
Before another first block, such as a fence or a quote, `Tab` writes the plain move without inserting a blank line.
The box still reads the moved marker as an empty item holding that block, even where Markdown reads the words above as a heading.
An existing blank line stays and keeps the paragraph separate.
In a textarea, the newline key on an empty item follows the same rule when it moves the item out of a sublist, removes its marker or ends the list.
When the newline key leaves its new item's marker line without words, at the end of the item's words or at the end of a line inside them, it also changes nothing if that new item would take a later block that stood outside the split item, or change that outside block's kind or words.
For example, Enter at the end of `-  a` changes nothing when the next line is `  - kid`, including when a continuation line `  b` stands between them.
Blocks already inside the split item still go into the new item.
The key also changes nothing where words typed at the caret it leaves would change a block that stood before typing: that block's kind, its value or the item that holds it.
The one block they may change is a paragraph that the key already left in the caret's item and that the typed words begin, as `b` in `- a`, `- ` and `  b`.
So Enter at the end of `- a` changes nothing before an empty line and `  ===`, which typed words would make a heading; Enter between `a` and ` b` in `- a b` changes nothing before an empty line and indented code, where typed words would narrow the new item's content column and give the code a leading space; and Enter on the empty sub-item of `- P`, `  - B`, `  -` and `para` changes nothing, as typed words would take `para` into the lifted item.
On the empty last item of a sublist whose parent item has blocks after that sublist, the newline key changes nothing.
On an empty item that holds a sublist, such as the outer item of `- - `, the newline key puts a new empty item right before it, and the item keeps its sublist; a textarea changes nothing where each way of writing that new item would change a block after the sublist or read the split item otherwise.
Dispatch nests an item at the parent item's content column, which the parent's marker and the whitespace after it set; under an empty parent with no task box, that is one column past its marker, however many spaces or tabs follow it.
A standard `- ` marker adds two spaces.
Tab stops are four columns apart.
A moved item takes the marker of the list it joins: its bullet, or its delimiter and the next number, and the items after it keep their numbers.
In a textarea, a list inside a footnote's definition is a list, as in a document, and lines of front matter at the start of the text are not list lines.
One undo restores the text, and the cursor or selection, from before one press of `Tab` or `Shift+Tab`.

To leave a list with the keyboard, press `Control+M`, then immediately `Tab` or `Shift+Tab`.
Use the Control key on a Mac too, not Command.
Another key or leaving the box cancels that exit.
The keyboard shortcuts list (`?`) names these list keys under **Writing**.
Outside a list, both keys move focus as before.
In a textarea, a line of a heading, a quote, a table or code inside a list item, its marker line included, such as `- # Title` or `- > Quote`, is outside a list: `Tab` and `Shift+Tab` move focus there, and the newline key adds a new line, as outside a list.
A list inside a quote is the exception: in `> - Bravo`, and in `- > - Bravo` where the quote stands on an item's marker line, the keys act on Bravo's item, the innermost one.
The existing send and close keys do not change.

## Versions

When the text settles, about two seconds after a change, Dispatch records a new version. The
controls at the end of the Spec tab row work with them:

- **Version** picks a version to read. An older version is read-only.
- **Name version** records the current text as a version and asks **What changed?** for a short
  description.
- **Diff vs current** appears while you read an older version, and shows how it differs from the
  current text.

Other documents carry the same controls in their header.

Every version records how big it is stored: a document's markdown in bytes, as a file's are. The
issue's Artifacts tab and the project's Documents tab show each document's latest size beside its
kind, and a document's version list shows every version's, so you can find a document close to
the 1 MiB limit without opening it.

## Deleting a document

**Delete** is in the header of each document of an issue, and on the document's row in the
issue's Artifacts tab. The issue's spec, a document that plays a role, such as `plan.md`, and a
project's document cannot be deleted, so they show no **Delete**. On a closed issue, **Delete**
says that the issue must be reopened first.

**Delete** asks `Delete <name>?` with the document's name, and says that the removal is permanent:
Dispatch keeps no copy of the document, and nothing brings it back. **Cancel** keeps the document.

Dispatch removes only a document of an open issue that is still untouched: made by typing a title,
never written in, and with nothing pointing at it or linking to it. A removed document leaves the
Artifacts tab and search, the issue's history records that it was removed, and its name is free
for a new upload. Every other delete is refused with a sentence that says why, shown in the
dialog: `409 ARTIFACT_NOT_UNTOUCHED` for a document that holds writing or a later version, an edit
not yet saved, or a comment, ask, review, approval request, check result, read mark or link, and
for the issue's spec, a document that plays a role and a file or an image; `400
ARTIFACT_PROJECT_DOCUMENT` for a project's document; `409 ISSUE_CLOSED` for a closed issue's
document. This Dispatch does not restore documents: a restore is refused with
`409 RESTORE_NOT_AVAILABLE`.

A document an earlier Dispatch marked deleted stays deleted. Its page reads **Deleted by** who
deleted it **at** the time, and says that this Dispatch does not restore documents yet. Dispatch
refuses a read or a write of such a document, and an upload under its name, with
`410 ARTIFACT_DELETED`; a delete of it answers `204` and changes nothing. Its comments, asks,
reviews, check results and references still read.

Only a person removes a document: an agent's `dispatch artifact-delete` is refused
`403 OAUTH_SCOPE_REQUIRED`.

## Edits that could not be sent

Your browser keeps each edit you type in a document until Dispatch has stored it, so a reload or
a lost connection loses nothing. Some kept edits can no longer be sent: the document was removed
or deleted, or the edit was typed against a version of the document that was rebuilt since. Your
browser keeps those too, until you discard them.

While your browser keeps such edits, the Inbox shows **Unsent edits that could not be sent**. It
lists each document they belong to; a document that was removed reads **A removed document** when
the edits do not name it. Each entry shows when the edits were saved and **Discard**. An entry
whose edits typed text shows that text as **Position unknown**, with **Copy text**; an entry that
holds only deletions or formatting changes says so, and has no text to copy. **Discard** removes
that entry alone, and is the only way an entry goes. Signing in or out removes none. A document
whose page you have open shows the same line beside its connection.

Edits saved while you were signed in show only to you, also when Dispatch does not let you read
their document. Edits saved by an older version of Dispatch name no person, so they show to whoever
signs in on that browser, once that person can read the document, or the document is gone.

## Comments in the margin

Comments on a document sit in the margin beside the text they are about. On a wide screen the
margin is a column on the right; `Shift+M` hides and shows it. On a narrower screen it opens as a
sheet from the bottom.

![A comment thread in the margin, next to its highlighted text](/legion/media/dispatch/margin-thread.png)

To comment, select some text.
A bar appears with these actions:

- **Comment** opens a comment on the selection. `Ctrl+Alt+M` (`⌘+⌥+M` on a Mac) does the same
  from the keyboard.
- **Suggest** proposes replacement text for the selection.
- **Ask** opens a question on the selection, with an urgency, options, and **Allow multiple**.
- **Define** shows what the selected words mean in this document, beside them.
  Dispatch reads the meaning from what it holds on the document's issue or project, and links to where it read it.
  It changes nothing in the document, and nobody else sees it.
  `Ctrl+Alt+Y` (`⌘+⌥+Y`) does the same while you edit, and `d` while you read.

You can switch between the first three in the composer before you send.
The selection is highlighted in the document, and choosing a highlight opens its thread in the margin.

Define is on every document of an issue or a project: in the editor, in a view you cannot edit, and in a past version.
It answers only where the deployment gives it a model.
Words in an ask block get the question's definition, with the asking agent's answer beside it when that answer comes within a minute ([Define](/legion/dispatch/inbox-and-asks/#define)).
A view you cannot edit offers no Suggest and no Ask.
A file, an image and an agent conversation's upload offer no Define.

A thread is a card with its replies in order. In a thread you can:

- reply,
- edit your own comments,
- **Resolve** the thread when it is done.

Resolved threads fold into **Resolved (N)**. A resolved thread has **Reopen**. The same comments
also appear on the issue's Conversation tab, one card per thread, where a resolved one is listed
under **Closed**.

A picture you paste or drop into the composer of a comment or a reply shows inline, and any other file is attached.

### Suggestions

A suggestion shows the text it would remove and the text it would add. A person decides it:

- **Accept suggestion** applies the change to the document.
- **Reject suggestion** closes it and leaves the text as it was.

Anyone can propose a suggestion, with **Suggest** or through an agent's tools. Only a person can
accept or reject one.

## Ask blocks

An ask block is a question written into the document itself, at the end of the section it is
about. It shows as a card with its urgency and the word **Decision**, and its options as rows you
can pick. It is an ask like any other: it appears in your Inbox too, and an answer or **Ask back**
made in either place shows in both. Your answer is kept on the ask, not in the document's text:
no version of the document holds your words or the options you chose. Answering, resolving or
declining the ask, or closing or reopening its issue, writes one version of the document. When the
answer, resolve, decline, close or reopen is that version's whole change, the version changes only
the ask block's `state` and, where the ask is answered, `answered_by` and `answered_at`. The block
of an open ask holds no `state`.

A person's **Rewrite** of an ask block ([Rewrite](/legion/dispatch/inbox-and-asks/#rewrite)) is a new version of the document.

To edit an ask block's options, click into its question. The option list appears for that block,
and folds away again when you click elsewhere.

When a document has open ask blocks, a link under the tab row, such as **2 open decisions**, jumps
to the next one.

A decision an agent made is a `decision` block in the spec's `## Decisions` part. It asks nothing.
The issue's Decisions tab lists it for your review
([Issues and projects](/legion/dispatch/issues-and-projects/#the-tabs)).

## Approvals

An agent can ask you to approve a document at its current version. Approval belongs to a version,
the way a code review belongs to a commit. Once someone has asked, the document header shows a chip
with the approval state:

| Chip | Meaning |
| --- | --- |
| `Awaiting approval` | Approval was requested and nobody has reviewed this version yet. |
| `Approved v12` | Version 12 is approved, and it is the latest version. |
| `Approved v12 · changed since` | Version 12 was approved, then a later version changed the document, and Dispatch did not carry the approval to it (below). |
| `Changes requested` | A reviewer asked for changes. |

Choose the chip to see the review history. Beside it:

- **Approve** approves the latest version. When the approved version is out of date, the button
  names the latest one, for example **Approve v13**.
- **Request changes** asks you for a reason, which goes back to the agent.

The request also reaches your Inbox as an **Approval requested** card. Answering either one is the
same review. When you approved an earlier version of the document, the card puts
`Approved at version N on <date> by <who>.` under the question, with a **Show diff** control that
shows what changed between that version and the one you are asked to approve, with every ask
block left out of both, so you read what changed outside the questions you already answered; the
agent's summary names it in a sentence.

An approval stands at the version it names. Dispatch carries it forward to a later version when
that version's text is the text approved, such as an edit undone exactly, or when every change
since that version is one of these, none of which changes a decision:

- An answer to an ask block that version holds, or the block's resolve or decline, whoever gave it.
  Such a change writes one version, which changes only the block's `state`, who answered and when,
  never the answer's words.
- A reading an agent wrote, changed or removed inside a decision or an answered ask.
- An attribute of an ask block that the server owns, which holds no answer.
- What Dispatch's decisions step wrote when it moved answered asks and decisions into the spec's
  `## Decisions` part.
- A check block that gains the mark `subject`, the mark `program`, or both, only where its block at
  that version lacked each mark gained, while keeping every mark that block held.

Dispatch then records an approval in the approver's name at the new version, with a reason that
begins `Carried forward from the approval of version`. The chip reads `Approved` at that version,
and the review history shows it carried, so nobody asks anyone to approve again what was only
decided or marked. An answer carries an approval that already stands; it never approves a document
nobody approved. After a carry, the approval stands at the version it was carried to, and the next
version is compared with that one: a check can gain one mark in an edit and the other in a later
edit, carrying the approval each time.
Any other change leaves the document `changed since`, and the next request shows you the diff:
other text, a mark a block already held changed or removed, a check's words or other attributes
changed beside its marks, an ask block added or removed, a decided ask block whose question or
options were changed, or a request for changes newer than the approval.

When the architect adds an ask block to a document you approved, that version leaves the document
`changed since`. Your own answer to that block, given in the browser or under a credential with the
approve scope, carries your approval again when it is the whole change since the version you
approved. If text that a person was editing in the browser is settled into the same version as an
answer, the approval does not carry, and the request goes back to its agent.

When Legion's design gate is on, Legion waits for this approval before it builds what a root
issue's spec describes.

## Block links

Every paragraph, list, and other block in a document has a stable link. Put your cursor in a
block and choose **Copy link to block** in the Spec tab row. The link ends in `#b-` and the block's
id. Opening it scrolls to that block and highlights it briefly. Dispatch gives each block its id.
Markdown an agent writes can name one as `{#id}`. Dispatch stores an id of any length, but a block
whose id is longer than 256 bytes is left out of the links between documents: text that links it
is no link, and nothing lists what cites it. A block link names its block only while the
document's key and name and the block's id, `<KEY>/<name>#<id>`, come to at most 2048 bytes, the
bound every reference is held to (References, below); a longer one names no block, and opening it
opens the document.

## References

Anything in Dispatch can be linked with a `dispatch://` reference: `dispatch://CORE-12` for an
issue, `dispatch://CORE-12/spec` for its spec, and similar forms for documents, asks, comments, and
messages. In a document or a comment, a reference shows as a link titled with what it points to.
Rest the pointer on a link, or focus it with the keyboard, to see a preview card.

A reference names what it points to only while the id Dispatch records the link under comes to at
most 2048 bytes: an issue's key, a document's `<KEY>/<name>`, a block's `<KEY>/<name>#<id>`, a
comment's or message's block's `comment/<id>#<block>` or `message/<id>#<block>`, or an ask's,
comment's or message's id. A longer one is no link: your text is posted as written. The
bound decides only what links: a document with a longer name is still read, edited and opened as
any other.

An id can be written short: 8 or more of the characters it starts with name the one item that
carries them, on a page address and in a reference alike, and the page then puts the whole id back
in its address, so an address you copy from the page keeps working. A short id two items share
opens a page listing both.

An issue key on its own, such as `CORE-12`, links to that issue once that issue exists, and `#`
with a question block's id links to that question of the document the text belongs to. Both show
their target's title and both join the **Referenced by** list below, as a `dispatch://` reference
does.

To write a literal `#id` in a document rather than a link to that question, put it in a code
span: a document keeps no escape of its own, since it stores `\#q2` as `#q2`, and code shows as
text on every surface.

Every issue, document, and ask has a **Referenced by** list of what links to it. A document page
shows the list open; an issue shows it in its header.

## Search

Press `Ctrl+K` (`⌘K` on a Mac), or choose **Search** in the sidebar, to open the palette. Press `/`
to open it for search alone.

![The search palette with actions for the current page above search results](/legion/media/dispatch/palette.png)

Search covers issue titles, the latest text of every document, comments, asks and their answers,
and messages. A query needs at least two characters and can be up to 1,000. You can use quotes for
a phrase, `OR` between words, and `-` before a word to leave it out: `"merge queue" -draft`.

A very long text made almost entirely of words that each appear once, such as a list of hundreds
of kilobytes of identifiers, holds more words than one search index entry can. Search then indexes
its opening part, the largest of its first half, quarter, eighth and so on that fits, up to the
last whole word in it, and does not index the words after it. When the opening part has no
whitespace before the cut, none of its words are indexed. An issue is always found by its key.

Results are grouped by the issue or document they belong to. Choosing a document result opens the
document and highlights the first place the words appear. Text typed into a live document can take
about two seconds to show up in search.

[Keyboard shortcuts](/legion/dispatch/keyboard/#the-help-and-the-palette) covers the palette's
other modes.
