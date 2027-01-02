---
title: Documents
description: Specs and other documents, versions, deleting, edits that could not be sent, margin comments, suggestions, ask blocks, approvals, block links, and search.
sidebar:
  order: 3
---

Every issue has one main document, its **spec**, on its Spec tab. An issue can hold other documents too, listed on its Artifacts tab, and a project can hold documents that
belong to no single issue, on the project's Artifacts tab. All of them work the same way.

![An issue's Spec tab, with the document in the middle and comment threads in the margin](/legion/media/dispatch/issue-spec.png)

## Editing

A document is live: you and everyone else with it open edit the same text at the same time, and
see each other's changes as they happen. There is no save button. Dispatch saves what you type as
you go.

A dot in the row above the text shows the document's connection: connecting,
connected, offline, or failed. Point at it to read which. A document left open stays connected
while nobody types in it: the page renews its presence every 15 to 18 seconds and Dispatch answers
each renewal (a page that can only read gets an empty answer, since it cannot change who is shown
present), so neither the page nor a proxy in front of Dispatch takes the quiet connection for a
dead one.

If a document stops taking text while you type, as when its connection closes or Dispatch is updated, the keys you press do nothing, and a line at the cursor says why.
When the document takes text again, the cursor and the selection are back where they were, unless you have clicked or moved elsewhere; if their place is gone, the line asks you to click into the text.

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
If no item can move, the text, caret and focus stay in place.
Decision options stay flat.
In a table, the keys move to the next or previous cell when there is one.

In the document editor, Redo of a list key restores the caret to where the key left it.
This applies to `Tab`, `Shift+Tab`, `Enter` in an item, and `Backspace` at its start in bullet and numbered lists and in checklists.
An Undo after that Redo puts the caret where the first Undo put it.

The same list keys work in a priority description, an issue's Conversation row, and every writing box.
In a textarea, put the caret on the marker line of a bullet, a numbered item or a checklist item.
The item and its descendants move together.
`Shift+Tab` also changes the indentation and numbers of later siblings to keep them as its children.
Other lines stay unchanged.
Dispatch uses the parent item's marker and following whitespace to set the Markdown indentation.
A standard `- ` marker adds two spaces.
Tab stops are four columns apart.
One undo restores the text before one indent or outdent.

In a document that takes text, `Tab` and `Shift+Tab` never leave the text.
In a table they move to the next or the previous cell.
Where they can move no item and no cell, nothing changes, and a line names the way out for a few seconds.
This holds on a document's page, in an issue's Conversation row and in a priority description.

To leave the text with the keyboard, press `Control+M`, then immediately `Tab` or `Shift+Tab`.
Use the Control key on a Mac too, not Command.
Another key or leaving the box cancels that exit.
The keyboard shortcuts list (`?`) names these list keys under **Writing**.
In a document that you can only read, and outside a list in a writing box, `Tab` and `Shift+Tab` move the focus.
The existing send and close keys do not change.

## Versions

When the text settles, about two seconds after a change, Dispatch records a new version. While somebody
goes on typing without such a pause, it records one about every minute. It records unsaved changes at
once when somebody accepts or rejects a suggestion, before the suggestion changes
the text. The controls above the text on the Spec tab work with them:

- **Version** picks a version to read. An older version is read-only.
- **Name version** records the current text as a version and asks **What changed?** for a short
  description.
- **Diff vs current** appears while you read an older version, and shows how it differs from the
  current text.

An issue's other documents carry the same controls in their header.

A project's document and a file that an agent saved open on one kind of page. Its header says how
big the version you read is and when it was saved. For a file, it also shows the start of the
SHA-256, with a button that copies all of it. The header has these controls:

- **Version** lists the versions that have a name, each with its age. **All versions** adds the
  ones without a name, below the ones with a name. When you close the menu, it hides them again,
  but for the one you read. While none has a name, the list holds them all.
- **Download** saves the version you read.
- **Compare** shows what changed from one version to another. For a document, **To** also offers
  **Current**, the text as it is now. For a file, Dispatch compares the size and the SHA-256 alone.
  A link to a block of the document, or a press on a comment, closes the comparison. On the page of
  the current text, it then shows that place in the text. On the page of an older version, a link
  shows the block in that version, and a press on a comment shows no place.

On a phone, **Download** and **Compare** are in the header's **More** menu (`⋯`), with a document's
**Correct title** and **Name version**.

Every version records how big it is stored: a document's markdown in bytes, as a file's are. The
issue's Artifacts tab and the project's Artifacts tab show each document's latest size beside its
kind, so you can find a document close to the 1 MiB limit without opening it. The version list
under an issue's document shows every version's size.

## A document that no longer opens: "document is outside the Proof schema"

A document whose stored blocks break the editor's rules, such as a table cell without a paragraph,
opens nowhere: the page shows this message, and a read or an edit answers `409 DOC_SCHEMA`. Its
older versions still open. The answer of a document that is broken in this way holds the sentence "A
person decides whether to replace the document". A `DOC_SCHEMA` without that sentence is a fault of
the server (`500`): do not replace the document for it.

**First try an ordinary edit with `dispatch doc-edit`.** It repairs a document whose only fault is a
typed block with no id, and loses nothing (see
[Document repair](/legion/dispatch/server/api-errors/#document-repair)). Where the edit is refused
too, put the document's last whole version in its place.

A person decides this, because the upload replaces the whole document:

- What was typed after the version you choose is lost. If an open page still shows those words, copy
  them first.
- Check that the document is still broken just before you upload. An open page can have mended it.
  Then Dispatch refuses an upload that names no version, and the mended text stays. The command
  below names none. The web page names the version that it finds when you pick the file, so if the
  document was mended before that, the upload replaces the mended text.
- Choose the newest version that is whole. In a damaged table one row is short.

**In the web page,** for a document other than a spec:

1. Open the document, then its menu **Version**. Where the menu ends with **All versions**, as it can
   on a project's document, choose that first, each time you open the menu. Until you do, the menu
   leaves out versions without a name, and the newest can be one of them.
2. Choose the version with the highest number. If it is not whole, choose the next lower number, until
   you find one that is. Do not go by the order of the menu: on a project's document, the versions
   with a name come first.
3. Save that version. On a project's document, choose **Download** while the page shows it. Under an
   issue's document, choose its **Download version** in the list **Versions**, after
   **Show all versions** where the list has that button. Open the saved file and check its tables:
   the page can fill a short row with empty cells, so only the file shows that a row is short.
4. Choose **Current** under **Version**, and load the page again. Go on only if it still shows the
   message. Choose **Upload** under the message, pick the file, and choose **Upload** again at once:
   the first one only opens the choice of a file.

**With commands,** also for a spec, whose slug is `spec` and whose file name is `spec.md`:

1. Find the document's id, list its newest 200 versions, newest first, and save the one you choose:

   ```bash
   dispatch api --path '/api/v2/issues/<KEY>/artifacts?slug=<slug>' |
     jq -r '.items[] | select(.slug == "<slug>").id'
   dispatch api --path '/api/v2/artifacts/<id>/versions?sort=-number&limit=200' |
     jq -c '.items | map([.number, .created_at, .size])'
   dispatch api --path /api/v2/artifacts/<id>/versions/<N> |
     jq -rj .markdown > last-good.md
   ```

2. Read `last-good.md`: it must hold the whole document, with the block of every ask in it, open and
   answered.
3. Run `dispatch doc-read --issue <KEY> --artifact <slug>`, and go on only if it still answers
   `DOC_SCHEMA` with the sentence "A person decides whether to replace the document".
4. Upload it. Name no token: with one, Dispatch refuses the upload.

   ```bash
   dispatch artifact --issue <KEY> --name <file name> --path last-good.md --force \
     --summary 'Back to version <N>'
   ```

| Part | Afterwards |
| --- | --- |
| The text of the chosen version | There |
| Words typed after it | Lost. What somebody typed in a page that was offline can come back when that page connects, so look through the document then |
| Comments, their replies, and asks opened on a selection | There with their quotes, but no longer placed in the text |
| Suggestions | There, but they can no longer be accepted |
| Ask blocks, open and answered | There, in their places |
| A person's approval | Kept where the text is exactly the approved version and the approval is still the newest decision (see [Approvals](#approvals)) |
| An approval by the architect of the parent issue | Lost, also with the same text |
| Links to a block | A link works where the Markdown names the block's id, as it does for an ask. Other blocks get new ids, so a link to one finds nothing |
| The version history | There, with one version more |

A rebuild does not mend such a document.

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

A delete that waits more than 5 seconds behind another write is stopped before it is saved and
answered `503 TRANSACTION_TIMEOUT`: nothing was deleted, and you can send it again. A delete whose
5 seconds end while Dispatch saves it is answered `503 TRANSACTION_OUTCOME_UNKNOWN`: it may have
gone through, and a look at the document shows whether it did. Sending it again is safe either
way: a second delete changes nothing.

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
or deleted, the edit was typed before the document's last delete, or it was typed against a
version of the document that was rebuilt since. Your browser keeps those too, until you discard
or apply them.

While your browser keeps such edits, the Inbox shows **Unsent edits that could not be sent**. It
lists each document they belong to; a document that was removed reads **A removed document** when
the edits do not name it. Each entry shows when the edits were saved, says whether they insert
text, delete text or change formatting, and offers **Discard**. Where the document is still there
and the entry's edits still fit it, your browser compares the document as it is with the document
after the entry, so the entry says exactly what it changes: a split or a join of a paragraph
changes neither text nor formatting, a change of a block's type or of how blocks group, such as
two list items merged into one, changes formatting, and the editor's own marks, block ids and
default attributes count as none of these. Where the document already holds every edit of an
entry, the entry says so. Otherwise (the document is gone, the edits no longer fit it, or the
comparison would be too large) your browser reads the saved edits alone, and the entry says so
and that the exact effect shows only against the live document. An entry whose edits insert text
shows that text as **Position unknown**, with **Copy text**. Where the entry's edits fit the
document and add to it, the entry also offers **Apply to this document**: your browser saves the
edits again as edits of the document as it is now, and sends them. **Discard** removes
that entry alone. **Discard** and **Apply to this document** are the only ways a saved entry goes;
signing in or out removes none. A document whose page you have open shows the same line beside its
connection.

An entry can hold a copy of the whole document as it was before a rebuild. It says so, and it offers
no **Apply to this document**, since that would add the old text beside the new: copy only what is
missing. Where your browser could not save an edit, its entry says that only this tab holds it, and
closing or reloading the tab loses it.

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
- **Ask** opens an ask on the selection, with an urgency, options, and **Allow multiple**.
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
A picture that Markdown names on another site does not show, since the browser loads pictures from Dispatch alone: paste or upload it instead.
A picture inside a link, such as a README badge, keeps its link, also where the picture itself does not show.
But where a change fits into the document only without the links around its pictures, Dispatch stores the change and takes all of those links out.

### Suggestions

A suggestion shows the text it would remove and the text it would add. A person or an agent decides it:

- **Accept suggestion** applies the change to the document.
  The button stands beside the open document and in the **Threads** tab, above the sentence that it changes, with the words that go and the words that come marked.
  The sentence follows the document while others write in it, and it stays while the suggestion's author edits the comment.
  Where only characters that cannot be seen go or come, the sentence shows each space as "␣" and each other one as its code, such as `U+00A0` for a no-break space.
  A line break that goes is such a character too, `U+000A`, and so is a new one in a code block.
  While the document's connection is lost, and until Dispatch has saved what somebody typed inside the suggestion's own words, the sentence stays and Accept is not there.
  Accept can also stay away after somebody has typed the last of those words again, the same as before.
  A card with no document beside it, as in the **Conversation** tab, has the link **Open in document** in its place.
  Dispatch refuses it where somebody has written other words between the suggestion's words, where the suggestion's text stands in several places, or where it has no place in the text any more.
  Reject it then, or make the suggestion again.
  Dispatch also refuses an accept that would remove a picture, a footnote reference, HTML, a divider or a block without text between the words.
  If an earlier accept removed one, choose the version from before that accept under **Version**, select what is missing and copy it, then paste it into the current document.
  If no version holds it, insert it again.
- **Reject suggestion** closes it and leaves the text as it was.

A person proposes a suggestion with **Suggest**, and an agent proposes, accepts or rejects one with its tools.

## Ask blocks

An ask block is an ask written into the document itself, at the end of the section it is
about. It shows as a card with its urgency and the word **Decision**, and its options as rows you
can pick. It is an ask like any other: it appears in your Inbox too, and an answer or **Ask back**
made in either place shows in both. Your answer is kept on the ask, not in the document's text:
no version of the document holds your words or the options you chose. Answering, resolving or
declining the ask, or closing or reopening its issue, writes one version of the document. When the
answer, resolve, decline, close or reopen is that version's whole change, the version changes only
the ask block's `state` and, where the ask is answered, `answered_by` and `answered_at`. The block
of an open ask holds no `state`.

[Rewrite](/legion/dispatch/inbox-and-asks/#rewrite) saves changes to an ask block in the document.
If the block already matches the rewrite, Dispatch saves the pending edits it used.
When the document settles, Dispatch adds a numbered version only if the content differs from the last version.
If Dispatch cannot save a pending edit for the initial rewrite, the card shows **Rewrite failed**.
If a later automatic refinement fails, the first rewrite stays in place.

To edit an ask block's options, click into its question. The option list appears for that block,
and folds away again when you click elsewhere.

When a document has open ask blocks, a link above its text, such as **2 open asks**, jumps
to the next one.

A decision an agent made is a `decision` block in the spec's `## Decisions` part. It asks nothing.
The issue's Decisions tab lists it for your review
([Issues and projects](/legion/dispatch/issues-and-projects/#conversation-spec-verification-plan-and-decisions)).

## Approvals

An agent can ask you to approve a document at its current version. Approval belongs to a version,
the way a code review belongs to a commit. Once someone has asked, the document header shows a chip
with the approval state:

| Chip | Meaning |
| --- | --- |
| `Awaiting approval` | A request for a person's approval is open. A parent approval does not clear it. |
| `Approved v12` | Version 12 is approved, and it is the latest version. |
| `Approved v12 · changed since` | Version 12 was approved, then a later version changed the document, and Dispatch did not carry the approval to it (below). |
| `Changes requested` | A reviewer asked for changes. |

Choose the chip to see the review history. Beside it:

- **Approve** names the version your page shows. When the approved version is out of date, the
  button says which one that is, for example **Approve v13**.
- **Request changes** names that version too. It asks you for a reason, which goes back to the agent.

If a new version is saved before Dispatch gets your review, Dispatch records nothing. The page says
so, and the review stays in **Pending changes** with the reason you wrote, until you review the
document again beside its title or choose **Discard**. Read the new version, then choose **Approve**
or **Request changes** again. The same holds for a **Retry** of a review that Dispatch did not
confirm. When a request covers several documents, this check is for the document whose header you
used.

On the page of an old version both buttons are unavailable. Open the current version to review it:
under **Version**, choose **Current**. While **Compare** is open on a project's document, the version
under **To** decides instead, also on the page of an old version. With **To** on **Current**, both
buttons are available and count for the version that **To** shows. With **To** on an older version,
they are unavailable.

The request also reaches your Inbox as an **Approval request** card. Answering either one is the
same review. When you approved an earlier version of the document, the card puts
`Approved at version N on <date> by <who>.` under the question, with a **Show diff** control that
shows what changed between that version and the one you are asked to approve, with every ask
block left out of both, so you read what changed outside the asks you already answered; the
agent's summary names it in a sentence.

An approval stands at the version it names. Dispatch carries it forward to a later version when
that version restores the approved text or when every change since that version is one of these:

- An answer to an ask block that version holds, or the block's resolve or decline, whoever gave it.
  Such a change writes one version, which changes only the block's `state`, who answered and when,
  never the answer's words.
- A reading an agent wrote, changed or removed inside a decision or an answered ask.
- An attribute of an ask block that the server owns, which holds no answer.
- A check block that gains the mark `subject`, the mark `program`, or both, only where its block at
  that version lacked each mark gained, while keeping every mark that block held.
- The `run` of a check block that version holds, which says how the check is run, such as the name
  of the test it runs. Its words, `negative_control`, `when`, `serves`, `surface` and every other
  attribute stay what was approved, and a check added or removed is no such change.
- Prose outside the blocks, such as queue instructions, moved to another place with its words
  unchanged. Prose added, removed or reworded is no such change.

A parent architect's approval carries forward only over the last two: a changed `run` or moved
prose. Editing only execution instructions needs no new approval.

Dispatch then records an approval in the approver's name at the new version, with a reason that
begins `Carried forward from the approval of version`. The chip reads `Approved` at that version,
and the review history shows it carried, so nobody asks anyone to approve again what was only
decided, marked or moved, or how a check runs. An answer carries an approval that already stands;
it never approves a document nobody approved. After a carry, the approval stands at the version it
was carried to, and the next version is compared with that one: a check can gain one mark in an
edit and the other in a later edit, carrying the approval each time.
Any other change leaves the document `changed since`, and the next request shows you the diff:
other text, a mark a block already held changed or removed, a check's words or other attributes
changed beside its marks and its `run`, prose added, removed or reworded, an ask block added or
removed, a decided ask block whose question or options were changed, or a request for changes newer
than the approval.

When the architect adds an ask block to a document you approved, that version leaves the document
`changed since`. Your own answer to that block, given in the browser or under a credential with the
approve scope, carries your approval again when it is the whole change since the version you
approved. If text that a person was editing in the browser is settled into the same version as an
answer, the approval does not carry, and the request goes back to its agent.

When Legion's design gate is on, Legion waits for this approval before it builds what a root
issue's spec describes.

Use `dispatch parent-approve` as the parent issue's architect when a child's spec or test plan is ready for approval.
You can approve statements that divide work already approved for the parent.
You can approve a test plan that keeps every agreed check at least as strong.
The test plan can add checks and edit agreed ones: you decide whether an edited check is still as strong.
Give the child's issue key and the current version of its spec, its test plan (Verification), or both.
Use `dispatch parent-approve --help` for the maps that link child statements and checks to approved parent blocks.

Dispatch records the parent issue, the architect, and the exact approved versions in review
history. A newer draft does not inherit this approval, except over a changed `run` or moved prose
(above). The standing approval read excludes
a review from a former parent.
Work outside the approved scope, removal of approved work, and weaker checks need a person's approval.
A person must also approve changes to term definitions in the child's spec or Verification.
An issue whose parent belongs to another project also needs a person's approval.
If a person requests changes, that decision stands until a person approves the document.
Dispatch records no new approval on refusal and reports the document, version, and reason.
Dispatch prints a notice instead of recording an approval if a document is missing, unreadable or at a different version.
A refusal that needs a person takes priority over a notice.
A parent approval leaves a person's open approval request unchanged.
The architect can use `dispatch request-approval` to ask the person to approve that version, even after the parent approves.

## Block links

Every paragraph, list, and other block in a document has a stable link. Put your cursor in a
block and choose **Copy link to block** above the text on the Spec tab. The link ends in
`#b-` and the block's id. Opening it scrolls to that block and highlights it briefly. Dispatch
gives each block its id.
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
with an ask block's id links to that ask of the document the text belongs to. Both show
their target's title and both join the **Referenced by** list below, as a `dispatch://` reference
does.

To write a literal `#id` in a document rather than a link to that ask, put it in a code
span: a document keeps no escape of its own, since it stores `\#q2` as `#q2`, and code shows as
text on every surface.

Every issue, document, and ask has a **Referenced by** list of what links to it. A document page
shows the list open; an issue shows it at the foot of its page, in every view but **Threads** and,
where the page has that tab, **Artifacts**.

## Search

Press `Ctrl+K` (`⌘K` on a Mac), or choose **Search** in the sidebar, to open the palette. Press `/`
to open it for search alone.

![The search palette with actions for the current page above search results](/legion/media/dispatch/palette.png)

Search covers issue titles, the latest text of every document, comments, asks and their answers, and
messages. Where the deployment turns it on, it also covers the text files uploaded to an issue or a
project, by the first 64 KiB of their latest version. The palette then says so below the results and
`dispatch search` above them, and both say it at each hit in a longer file. A query needs at least
two characters and can be up to 1,000. You can use quotes for a phrase, `OR` between words, and `-`
before a word to leave it out: `"merge queue" -draft`.

A search of more than 150 different words uses 150 of them to find and count matches by keyword:
words with a digit first, then longer words. The palette and `dispatch search` then say how many
words were left out. Quoted phrases and excluded words still apply in full, and search by meaning
still reads the whole text.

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
