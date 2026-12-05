# Composer drafts

This file gives the rule that every composer of the web app follows for a draft that the person did not send.
The `draft-matrix.*.test.tsx` files test each composer host against this rule.
The code of the rule is in `useKeptDrafts.ts`, `held-sends.ts`, `unsent-drafts.ts` and `useDraftHomes.ts` in this directory, and their comments give the details.

## The rule

A composer's draft - typed, refused or stopped - goes where the person takes it, and stays where the host moved away from.
A typed draft is text that the person wrote and did not send.
A refused draft is the draft of a send that Dispatch refused.
A stopped draft is the draft of a late send that the person stopped, which Dispatch may have delivered.

The address of a draft is the owner that the draft is for, and the reply that it answers, if it answers one.
For the margin's compose, the address also holds the words of the document that the draft is about.
For the issue page's box, the address also holds the statement that the draft comments on.
For an edit, the address is the comment that the edit changes.

## A move of the person

The person moves a composer with the controls of the composer: Cancel reply, Escape over a reply or a statement, or a control that the host draws for the composer, such as the issue picker of an Agents row.
Such a move takes the draft to the new address, with its refusal and with the files that the person pasted into it.
Send and Retry then go from the new address, under a key of their own.
A pasted file that finishes its upload after the move adds its reference to the field at once, and the reference names the owner that the file went to.
A move of the person does not use the key of a stopped send away from its own address, because Dispatch may have delivered the send there.
So the carried send goes on as a new write, and its refusal says that Dispatch may have delivered the first send.

A move of the person can end the reply or the statement, and so arrive at the owner's own address: Cancel reply in the docked composer or in an Agents row, or the end of a reply or a statement in the issue page's box.
Where the owner's own address keeps a refusal or a draft, and the composer has no send out, that move carries nothing.
Then the composer keeps its draft for the address that it leaves, and shows the draft of the owner's own address.

## A move of the host

A move of the host carries nothing: another row, another thread, a Reply on a message, or the Back of a phone thread view.
Send refuses a press at an address that is not the address of the refusal, and the composer says the address that the draft was written for.
Text that the person types while the host holds the composer away from the address of a refusal is kept for the address that the composer shows, and the refusal keeps its own draft.

A typed draft stays too.
A composer that has a send name keeps a typed draft for the address where the person wrote it, unless the composer is a standing box or an inline reply, or its host keeps the draft itself, as the Inbox's compose dialog does.
Such composers include the docked composer, the composer of a phone thread view, the composer of an Agents row, the issue page's box, the margin's compose and the editor of a comment.
A host can move such a composer from reply to reply, or take it off the page.

A standing box and an inline reply keep one draft under their send name, whatever address they show.
So a newer message that the host moves a standing box onto leaves the draft in the field.

When a composer that keeps drafts by address arrives at an address and has no send out, it puts the draft kept for that address in its field.
An edit over a comment that another writer changed is the exception that "An edit" below gives.

A composer that keeps drafts by address can keep a draft for a reply or a statement that it does not show.
For such a draft, it says that the text is kept, whose post the text answers or where the person wrote it, and the way back to the draft.
A draft kept for a reply that the host no longer lists, or lists as deleted, has no Reply to go back by.
The composer draws the text of that draft beside its field, with words that say what became of the post, and offers Discard my draft.
At the owner's own address, while the field holds no draft and no send of its own, it also offers Use it here, which puts the draft in the field.
The issue page's box does the same for a draft kept for a statement that its outline no longer draws.

## The margin's compose

The margin holds one open compose for each document.
Leaving a document leaves its compose open, and a compose opened on another document leaves it open too.
When the person comes back, the compose shows its text, unless something ended the compose, such as a reload of the page.
The margin's compose keeps a draft for the words that the person wrote it about, with the kind that the person wrote it as.
The compose draws no line that names a reply or a statement for a kept draft, because each of its drafts answers no reply and is on no statement.

A newer compose on the same document is a composer of its own.
On a document that takes marks, it puts no earlier draft in its field by itself.
A typed draft, or a draft that a refusal gave back, stays kept for its words, and the refusal goes.
A stopped send waits aside whole, because Dispatch may have delivered it.
The newer compose offers one of these beside its field: the stopped send first, else the newest draft kept for other words of the document.
While it offers one, its field and the fields of an ask are read only, and Send refuses.

The offer names the quote that the draft was written for, and the kind that the draft was written as where the compose has another kind.
For a stopped send, the offer also says that Dispatch may have delivered the send, and that a send from here is a new message.
Only Use my draft puts the offer in the field, with the options and settings of an ask.
For a stopped send, Use my draft carries the send into the compose as a move of the person carries one, so Retry and Discard draft stay with it until the person sends or discards it.
Use my draft changes neither the kind of the compose nor its mark, and a stopped send that it carries takes the words and the kind of the compose.
On a closed issue's document, where neither the stopped send nor the compose has a mark, the stopped send keeps its own words, kind and send key.
Discard my draft drops the offer, and so does the Discard of the compose.

A compose of a kind that its closed issue refuses offers no Use my draft.
A closed issue's document takes no mark, so a compose there names its words by their quote and by the occurrence of the quote that the person selected.
There, a newer compose at the same words takes into its field a draft that was kept for those words before it opened.
The compose that the newer compose replaces keeps its typed text only after the newer compose read what is kept, so the newer compose neither shows that text nor offers it.

The kind switch of a compose keeps the draft in the field.
Where the switch succeeds, the margin writes the mark again under a new id, and moves the refused or stopped send of the compose to that mark with its key.

## The phone thread view

On a phone, the thread view has a composer of its own.
Where that composer holds a draft or a send, its Cancel reply, and Escape in its field, offer the draft to the docked composer at the issue's own address.
The docked composer takes the draft only while it shows the issue's own address and holds no draft and no send of its own.
Then the refusal goes with the draft, and the thread composer ends.
Otherwise, the thread composer is put away as it stands, and the docked composer keeps its own draft.

A reply put away waits for the comment that it answers.
While the list holds that comment and the comment is not deleted, the docked composer says that the reply is kept, and the Reply of the comment brings the reply back.
Otherwise, the docked composer draws the text of the reply with Discard my draft, and with words that say what became of the comment.

The thread composer stays mounted while it answers a comment and none of the reads of the Conversation is out or failed.
It shows again in its thread unless the person put it away.

The Back of a phone thread view, in the margin and in the Conversation, only closes the view.
It does nothing while the reply of the thread's card is out and the client deadline of that send has not passed.
After that deadline, Back closes the view, and the request goes on.
Back discards no draft and no send.

## The inline reply of a thread card

The inline reply of a thread card has no other composer to go to.
So its Cancel reply, and Escape in its field, end the reply and keep the draft under its own send name: typed, refused or stopped.
While its root comment is not deleted, the closed card says that the reply is kept and how to continue it.
In the margin, the Reply of the card brings the draft back with its refusal.
In the Conversation, Expand thread brings it back.
Where the root comment is not deleted, the thread opened again mounts the reply composer of the card again, and that composer takes up the kept reply.

In the Conversation, another composer can answer the root comment of the card: the docked composer above the phone layout, and on a phone the composer of the thread view.
While it does, the card hides its own reply composer, which keeps its draft.
On a phone, the card shows its reply composer again while the person has put the thread composer away.

Under a root comment that its author deleted, the card draws no reply composer, so no control continues the reply.
The card then draws the text of the reply, open or closed, with Discard my draft.
The card sends nothing of the kept reply until the person presses a control.

## An edit

The editor of a comment keeps what the person wrote in the same way when its host takes it off the page.
It does so on any such move, for example Collapse thread, another thread opened in the margin, the Back of a phone thread view, a filter or a resolution that takes the thread or the comment out of its list, the loading or error line in place of the list, leaving the issue or the document, and the margin's Pinned tab.
The editor keeps the edit with the body of the comment that the person wrote the edit over.
The editor drawn for that comment next puts the edit back in its field only while the comment still holds that body, or reads as the edit would save it.
Over a body that another writer changed, the field shows the newer body, read only, and the edit waits beside it with words that say that the comment changed since the edit was written.
Save refuses until the person presses Use my edit, which puts the edit back in the field for their own Save, or Discard my edit.
So nothing is saved over a version of the comment that the person has not seen.

A change under an open editor does the same: the field takes the newer body, and what the person wrote waits beside it.
The editor keeps that edit at once, in its refusal or for the comment with the body that it was written over, so a move of the host loses nothing.
While a save of the editor is out, the field only takes the body.
The Conversation keeps the open editor of each thread by the root of the thread, as the margin keeps its own, so a phone thread view drawn again opens with it.

## A reload

The drafts of the composers, under a send name and by address, are kept in the tab's `sessionStorage` (`unsent-drafts.ts`, `features/inbox/draft-store.ts`).
The sends that the composers hold, out, refused or stopped, are kept there too (`features/writes/write-storage.ts`).
A reload of the page keeps both, and closing the tab drops both.
So after a reload, the composer drawn at an address shows the draft kept for that address, or the send kept for it with its note.
The margin's compose is the exception that "The margin's compose" above gives.

A store keeps a draft in the tab only once it knows who is signed in.
It keeps no draft that is longer than its bound for one draft (`DRAFT_KEPT_UNITS`), and no draft that would take the text of the store past its bound for all drafts (`STORE_KEPT_UNITS`).
It also keeps no draft where the browser refuses the write or gives the page no storage.
Where a bound or the browser stops the tab from keeping a draft, the page says so.
A draft that the tab does not keep is in the page alone, and a reload loses it.

A lapse of the session keeps the drafts for the sign-in after it.
A sign-out of the person in any tab of the browser forgets the drafts of that person, and a sign-in of another person forgets every draft.
