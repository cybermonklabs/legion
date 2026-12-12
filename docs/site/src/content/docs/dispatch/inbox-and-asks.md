---
title: The Inbox and asks
description: How the Inbox lists your questions and threads, and how to answer, reply, ask back, snooze, and approve.
sidebar:
  order: 1
---

An **ask** is a question that needs a person's answer. An agent opens it on an issue or on a
project document. It can offer options to pick from, allow more than one pick, and carry an
urgency: Blocking, High, Medium, or Low.

The Inbox is where you find and answer them, and it holds your threads as well: a thread you
wrote in that somebody has written in since, and a message you sent an agent that it has
answered. One list, one bar over it, one place to look.

<video controls preload="metadata" poster="/legion/media/videos/answer-an-ask.jpg" style="width: 100%" aria-label="Walkthrough: answering an ask in the Inbox">
  <source src="/legion/media/videos/answer-an-ask.mp4" type="video/mp4">
  <track kind="captions" src="/legion/media/videos/answer-an-ask.vtt" srclang="en" label="English" default>
</video>

## The two columns

From a window 1024 px wide or wider, the Inbox page is two columns. The left column lists
everything waiting for you, each as a short row: what kind of row it is, what it is about, when
it was last written in, and the issue or document it belongs to. The right column holds the row
you selected, whole, and takes all the width the list leaves.

An issue's row shows its approval state.
If the issue has approval steps, the row shows the first step that does not have current approval.
If all steps have current approval, it shows the last step.
The reading column shows all the steps, and a row with no issue has no approval mark.

![The Dispatch Inbox in two columns: the list of open questions and unread threads on the left, grouped by priority, and on the right the selected question's card, holding the spec the question was written in, open at the question's section.](/legion/media/dispatch/inbox.png)

Drag the line between the two columns to make the list wider or narrower: the list keeps at
least 320 px and the right column at least 480 px. The line is also a slider: give it the
keyboard focus and the arrow keys move it 24 px at a time, and double-click it to put it back
where it started. Dispatch keeps the width you leave it at, in this browser.

What the right column shows follows the row:

- A question an agent wrote as an ask block opens as its card. The card holds the document the
  block is in, open at the section the block sits in. **Skip to the answer** brings the block
  itself into view.
- A request to approve a document opens its latest version inside the request's card, with
  **Approve** and **Request changes** under its thread.
- A question anchored on a quote, and a question on no document, open as the card described in
  [Answering an ask](#answering-an-ask).
- A thread opens whole — every message in it, and the box to reply at the end. A thread anchored
  in a document opens inside that document, under the text it is anchored to.

The Inbox selects its first row when it opens.
Click a row to select it, or press `j` or `k`.
The arrow keys do the same while the focus is in the list.
If the selected row is still shown in the list, stepping from that row or its reading column moves keyboard focus to the destination.
A step from a reading column that shows a question withdrawn or answered elsewhere leaves the focus in the column.
The page's address (`?item=<id>`) keeps the selection across links and reloads.

A question the agent withdraws, or that somebody answers elsewhere, leaves the list once focus and the pointer leave its row.
If it was selected, the Inbox selects the next row unless the column is keeping an answer you typed.

Three things stay in the column until you select another row: a question you had typed an answer
into, which is shown closed with your text to copy; a question whose answer you sent and the
server has not decided yet; and a thread you have just read, which is drawn as read where it
stands rather than disappearing under you.

## Below 1024 px

In a window narrower than 1024 px, a phone's or a third of a wide screen's, the Inbox page draws
the layout [On a phone](#on-a-phone) describes: one bar over the list, short rows, and nothing
opened by itself. Tap or click a row, or focus it and press `Enter`, and what the right column
would show takes the place of the list, full width, under one strip.

The strip's **←** goes back to the list, at the row you opened, and so do the browser's **Back**
and `Escape`; a screen reader names it "Back to the Inbox list". The opened row has no checkbox:
`x` marks it, or its row's checkbox in the list. Answering, snoozing or dismissing the row opens
the next one, as the right column does; after the last one you are back at the list. A row that
leaves your Inbox while you read it - the agent withdraws it, or it is answered elsewhere - takes
you back to the list at its place, which says "This item left your Inbox." until your next key or
click, or until the window is 1024 px wide.

The row you opened is in the address, so a link or a reload opens it again. The first row the
right column picks by itself from 1024 px is not one you opened: when the window narrows, the list
shows.

The [Inbox drawer](#opening-the-inbox-as-a-drawer) has no second column. It opens one row at a
time as a card; the other rows stay compact. An open thread offers **Open**, **Mark read**
and **Dismiss**.

## How the list is ordered and grouped

The Inbox opens newest first, grouped by priority: one band per priority, P0 at the top, rows
whose issue has no priority last, and everything you snoozed in a folded **Later** band at the
end.

A band draws 50 rows. Where it holds more, **Show more** under it draws the next 50.

**View**, near the end of the bar (an item of **More** where the bar is narrower than 640 px,
or in **Inbox options** on a phone), changes all of that:

View holds two groups, each choice a row you press to open its options under it:

- **List**, with **Sort**: **Newest first**, the default, or Priority, Urgency, Type, Project, or
  Assignee. Whichever you pick, rows that match on it are newest first within it. And **Group**:
  the same five fields, plus **Waiting on** and **None**. **None** is one list with no headings.
  A band is drawn only when it holds a row, and a snoozed ask is in **Later** whatever you group
  by. In **Done** both are held, since Done lists what you handled newest first.
- **Threads**, with **Thread order**: whether a thread's replies read **Oldest first**, the
  default, or **Newest first**. This choice is yours everywhere: it sets the order of every thread
  in Dispatch, not only the ones in the Inbox.

The sort, the grouping and the view are part of the page's address, so a link
carries the view you are looking at. The thread order, the column width and the bands you folded
are kept for your browser instead.

### Waiting on

**Group by → Waiting on** bands the list by whose turn it is:

- **Waiting on you** holds the asks where it is a person's turn, and every thread, since a thread
  is waiting for you to read it.
- **Waiting on agents** holds the asks where an agent owes the next reply. Your own **Ask back**
  puts an ask here, and so does an agent's progress note.

The split follows whose turn it is, not who wrote last. In the drawer, where a row holds its own
card, the row shows a chip such as `Planner replied` when an agent wrote last and the turn is
still yours.
A card says whose turn it is only where the turn is not yours: `Waiting on <agent>`, or `Waiting on <person>` for a question that waits on another person.

### The switch and Filter

**All** and **Blocked on you**, the switch at the start of the bar, choose which part of the
Inbox you see. **Blocked on you** counts the open asks that wait on you and that you have not
snoozed, and every credential request waiting on you, whatever the filter is set to, and shows
no number while nothing waits on you. Hold the pointer on it to read the count with the oldest
one's age, for example `Blocked on you: 2 items, oldest 6h`. Choose it to narrow the list to the
asks waiting on you: it takes the filters and the search text off, keeps the sort, the grouping
and the view, and the credential requests stay above the list. **All** takes this choice off.
The choice is in the address, as `?section=needs-you`; it draws no chip, and **Filter** does not
count it. The switch is not shown in **Done** or while the list is narrowed to one
agent's asks, and choosing either of those takes **Blocked on you** off.

**Filter**, after the switch, opens five field rows: Priority, Urgency, Type, Project and Assignee.
Each shows its current values; press it to open its choices underneath. Priority, Urgency and Type
show all five choices without a search box. Project and Assignee have a search line. Each value
counts the rows the other fields keep. The panel scrolls in a short window; its rows keep their height.

Type is the field that tells the kinds apart: Question, Decision, Approval, Comment, Message and
Agent message. A thread row takes the type of the item its thread starts from, so the thread of an
answered question is a Question, and an approval request's thread is an Approval.

When the bar is at least 640 px wide, the values you pick appear as chips after **Filter · N**, and a **+N more** chip holds any that do not fit.
Use **Clear filters**, the × beside **Filter** on the wide bar or the row at the panel's foot,
to remove all five field filters and any agent narrowing at once.
It leaves the search text, sort, grouping, view and switch as they are.
Below 640 px, the chips leave the bar and **Filter** shows their count on its icon. On a phone,
**Inbox options** counts them instead and opens the fields directly. Untick a value inside its
field to remove it, or choose **Clear ‹field›** to clear that field alone.
The filters are in the address as well, so you can link to the narrowed list.

A credential request is an agent asking you to let it use a secret, or a machine asking to start
agent sessions as you. Pending ones are listed under **Credential requests**, above the list.
A **Secret request** links to its page on the Secrets Broker, where you approve or deny it, signed
in to the broker ([approve a request](/legion/broker/guides/approve-a-request/)); Dispatch itself
decides no secret request. A **Machine login** links to Dispatch's machine-login page, where you
type the code the machine shows and approve or deny it
([log a machine in](/legion/broker/guides/log-a-machine-in/)). They count toward the sidebar's
**Inbox** number and **Blocked on you** like an ask that waits on you. A request whose deadline
passed before anybody decided it stays in the list, marked **Expired** with its deadline, with no
link, until you click **Dismiss**; nobody can decide it, so it counts toward neither number. The
Inbox says `Nothing needs you` only when your own list holds no ask and no credential request still
waiting on a decision; with the filter on someone else it says `Nothing matches this filter`, and
with the filter cleared, `Nothing needs anyone`. An open Inbox picks up a new request, or one that
is no longer pending, within moments on its own - no reload needed.

The list does not move under a moving pointer. If the Inbox refreshes while your pointer travels
across it, the rows stay put until the pointer rests, leaves the list, or you click.

### Whose asks you see

Every ask waits on one person: its explicit recipient, else the assignee of its issue, else the
project's default assignee. Every project names a default assignee, so every ask reaches
somebody. The **Assignee** field inside **Filter** picks whose asks the Inbox holds. Its value
reads **You** by default. Its choices offer you, **Unassigned** and everyone who has signed in,
plus any person the address names. Pick as many people as you like; the row names them or shows
a count. Clear the field to see **Everyone**.

- The Inbox opens on your own asks every visit: the asks waiting on you. Dispatch
  remembers nothing between visits.
- **Unassigned** holds the asks Dispatch names no person for, and there are none of those while
  every project names a default assignee, so it shows an empty list.
- Clear the filter to see every open ask.

In **Done**, **You** keeps every ask you answered or replied to, whoever it waits on now.
Picking another person narrows those asks to the ones waiting on that person.

The **Assign to me** button is on an ask whose issue nobody holds: the issue has no assignee,
whoever the question itself waits on. The card's head offers it. Choosing it makes the issue
yours, so an ask nobody handed on is in your own list, and your counts, from then on. An ask on a
project document belongs to no issue and never has one.

To hand an open question to somebody else, choose **Hand this question to…** in the card's menu, or press `a`, and pick the person.
An open question waits on its explicit recipient, named when it was asked or by a hand-on; without one it waits on the issue's assignee, or on the project's default assignee when nobody holds the issue or the question is on a project document.
Hand a question on and it leaves your list and joins theirs, wherever its issue goes after that; hand it back to the issue's assignee and it follows the issue again.
The card works the same wherever the question is drawn: the Inbox, the issue page and a document's margin.
Once the question waits on somebody else, the line under it reads, for example, `Waiting on bruno, handed on by dana 20 minutes ago`.

The filter is part of the page's address: one `?assignee=` value per person, each a login or the
word `unassigned`, so a link carries the list you are looking at. `?assignee=everyone` is the
cleared filter, and an address with no `assignee` is your own asks.

The header line between **Inbox** and **Done** holds the **Search asks** box. From 1024 to
1279 px wide the page draws no header line, and the box stands in the bar, with **Done**. Type into
it and the list keeps the asks that hold every word you typed, wherever each word sits: in the
issue key, in the issue's title, in the question itself, or in who asked it — a person's login,
and for an agent the session it wrote from, the title that session started under and the person
who runs it. An ask on a project document, which belongs to no issue, matches the document's name
too. Capitals make no difference. The `f` key puts the focus in the box from anywhere on the
page, and `Escape` there puts it back on the selected row, or on the first row when no row is selected.

The box narrows the list the Inbox already holds, as the **Assignee** filter does: nothing is
asked of the server again, so the sections, their counts and the keys that walk the list all
follow what you typed. An ask the text hides drops out of the count of ticked asks and out of the
snooze that acts on them, and keeps its tick for when it comes back. The credential requests above
the list and the **Blocked on you** count are not narrowed. When no ask holds every word, the list
reads **Nothing matches this text**.

The text is part of the address too, as `?q=`, so a link carries what you searched for as well as
whose asks you were looking at.

While the filter names anybody but you alone, the **Waiting on you** band reads **Waiting on a
person** instead, since those asks wait on whoever holds them.

The Inbox's **Blocked on you**, a project's **Blocked on you** pill and the Agents page's
**Needs you** pill mean one thing wherever they appear: the open asks whose turn is a person's,
that wait on you and that you have not snoozed. The Inbox's switch adds the credential requests
waiting on you, and so does the sidebar's **Inbox** number, which adds your unread threads on top
of both; a project's pill counts no credential request, because a request belongs to no project.
None of them follows the filter, so a widened filter lists more asks than the number beside the
Inbox.

The Agents page links each agent's asks too. Its **Needs you** and **Waiting on agent** pills open
the Inbox narrowed to that agent's asks. The bar shows an `Asks from <agent>` chip, and Filter
shows an **Agent** row with its own **×** and a **Live conversation** link. On a phone these rows
stand in **Inbox options**, so the agent's [live view](/legion/dispatch/agents/#the-live-view)
and the control to remove its narrowing remain reachable there.

### Later and snooze

You can put off an ask instead of answering it now. Every ask has a **Snooze** control with four
choices in the open card's head, on the Inbox page and in the drawer:

| Choice | Comes back |
| --- | --- |
| Later today | In three hours, but never after the end of your day. |
| Tomorrow | At 09:00 tomorrow, in your own time zone. |
| Next week | At 09:00 next Monday, in your own time zone. |
| Until I clear it | Only when you end the snooze. |

A snoozed ask moves into the folded **Later** band, which is there whatever you group the list
by. Open the band to see when each ask comes back and to end a snooze early. A snooze outranks
whose turn it is: an agent replying to a snoozed ask does not bring it back, and it does not
count toward the sidebar's **Inbox** number or **Blocked on you**. A thread cannot be snoozed: it
is read or it is not.

To snooze several asks at once, tick each row's checkbox, or press `x` on the row the right
column is showing (on the focused row where there is no second column). A bar appears over the
list, at the foot of the window (at the top on a phone, as [On a phone](#on-a-phone) says), so
no row moves: it reads `3 selected`,
with the same four choices and **Clear selection**. If the server refuses some of them, the bar
says how many and why, and those rows stay ticked. Press `Escape` with no row focused to drop
every tick.

To tick many rows at once, tick one row's checkbox and then shift-click another's: every row the
list draws between the two takes the clicked row's new state, ticked or unticked, asks and
threads alike. The range runs from the last row you ticked or unticked without the shift key,
in the order the list draws its rows now, so a folded band, rows behind **Show more** and rows a
filter or the search hides are not in it; in **Done** it runs over every row the
view has loaded. A second shift-click from the same row gives its own range, and the rows of the
first it leaves out go back to how they stood. After **Select all** or **Clear selection** the
next shift-click ticks or unticks its own row alone, which the range then runs from. From the
keyboard, `Shift+X` takes the same range to the row the right column is showing (to the focused
row where there is no second column, and in the Inbox drawer), and `Shift+J` and `Shift+K` move
to the next or previous row and take it there; with no row to run from, they only move. A
shift-click selects no text on the page.

## Replies and agent messages

Some rows in the Inbox are threads rather than open questions:

- A thread you wrote in — an ask, a comment thread, a message thread on an issue — that somebody
  else has written in too, whether you have read it or not. Its row has the type of the item the
  thread starts from: an ask's thread is a **Question**, a **Decision** or an **Approval**, as its
  ask is, a comment thread is a **Comment**, and a message thread on an issue is a **Message**.
- An **Agent message** row is a one-off message you sent an agent session that the session has
  answered.

A thread row shows what the thread is about, who it belongs to, and when it was last written in,
with a dot while it holds something you have not read. Open the row and the thread is drawn
whole: every message, each one you have not read marked **New**, and the box to reply at the end.
A reply you write here goes exactly where one written on the thread's own page goes.

Reading a thread marks it read and leaves its row in place.
**Mark all read**, in the bar's **More** (⋯) or in **Inbox options** on a phone, marks every thread the filtered list shows.
Under the **Type** filter it marks only the threads of the types you picked, so **Comment** and
**Message** leave every ask's thread unread.
The marks change at once.
If the server refuses the request, the marks come back and the line under the bar says `Nothing was marked read.`
A reply that arrived after the list loaded stays unread.

Replying to a thread keeps it in your Inbox: its row stays where it is, drawn as read.
An answer, an approval, a request for changes or a decline takes the ask and its thread out of
your Inbox, and out of nobody else's.
A new write by somebody else in a thread you took part in puts it back in your Inbox, unread, also
the thread of an ask you answered.

To remove a thread, choose **Dismiss** in the open card's head, beside **⋯**.
Compact list rows have no Dismiss control.
Press `e` to dismiss the current thread.
If you select several rows, the selection bar dismisses them together.
An open question has no **Dismiss** control: answer or snooze it instead.

**Dismissed**, on the Inbox header line, in **Inbox options** on a phone, or in the drawer's **More**, opens the windowed dismissed-threads list (`?show=dismissed`), newest dismissal first.
The view loads the next page when you scroll near the end of the rows it has loaded.
You can also choose **Show 200 more** to load the next page.
Choose **Move to Inbox** to put a thread back.
A new reply from somebody else brings the thread back unread.
Your reply from the **Dismissed** view leaves the thread there.

When **Dismiss**, **Snooze**, or **Move to Inbox** on the selection bar removes rows, keyboard focus moves to the row after the last one you acted on.
If no row follows, focus moves to the nearest row before it that you did not act on.
If no row remains, focus moves to the empty message.
**Clear selection** returns focus to the last checkbox you marked if its row is still listed.

The **Type** filter has a value for each type, so **Comment** and **Message** narrow the list to
the comment threads and the issue message threads, which is also what the address `/replies` opens.

Opening a thread row in the drawer shows its card, with **Open**, which goes to the thread's own
page, **Mark read** and **Dismiss**.

## Writing to agents

You can write to one or more agent sessions from the Inbox, as you can from the Agents page.
Press `n`, or **New message**, the filled button at the end of the bar (its ✎ alone on a phone
or where the bar is narrower than 640 px). The Inbox drawer has both too. The dialog sends
through the same requests as the Agents page.

Pick the recipients in **Recipients**. The list holds the live sessions, and its box narrows
them as you type. Under the list, each recipient shows its state before you send:

- **Running**: the session is live.
- **Unresponsive**: the session has missed its heartbeats. It has not ended, and messages sent to
  it are stored until it answers, as the Agents page says of such a session.
- **Running state unknown**: the page has not read the list of live sessions yet, or its last
  read of the list failed.
- **Not listed**: the live list does not hold the session. It may be stopped, and then the Envoy
  listener knows it and the message is stored for it. Or the listener may not know it at all,
  and then a broadcast leaves it out. A direct message or a comment can instead report a failed
  delivery. The receipt tells you whether that recipient's message was stored, failed or was left
  out.

The **Issue** picker is above the message box whether you pick one recipient or several. With
an issue picked, **Send** posts one comment that mentions each recipient. You can read it in
the issue's **Conversation**. For two or more recipients, each mention uses the **Delivery mode**
you pick. An issue comment can reach at most 10 distinct agents or roles, including ones you
mention in the text. References in code do not count. The dialog refuses more without sending
anything.

With no issue picked, a message to one recipient goes to the session directly. A message to two
or more is a broadcast to at most 100 sessions. Each session gets a copy and replies in its own
thread, which appears as an **Agent message** row. References in a broadcast's text do not add
recipients. Your message stays as you add or remove recipients, or pick or clear the issue.
If you close the dialog with **Cancel**, `Escape` or a click outside it while it holds a message,
it asks **Discard draft?** first, and **Keep** leaves the message as it was.
While a message is on its way, you cannot close the dialog or change recipients.
If an earlier message, model change or thinking change to the same session delays your direct
message, select **Stop trying** to stop the earlier request without leaving the dialog.
Return to the original recipient and destination to see a stopped or refused send.
Below the editor, a separate notice shows the exact text you typed for each other unconfirmed
send to that destination. **Retry** sends the text in the editor, as **Send** does.
If you change the destination for that recipient, the editor names where each earlier unconfirmed send went, even after its key expires.
It names each as what it was there: a comment that may have been posted, or a message that may have been delivered.
Sending from the new destination is a new write, so your text may appear twice.
The editor does not show a Dispatch refusal at another destination.
For an unconfirmed send, Compose reuses the original key and request within 24 hours of the first attempt if the text and destination match.
After that, sending the same text makes a new comment on the issue, or a new direct message.
If the first comment was posted or the first message delivered, the same text can appear twice.
If no send matches, Compose makes a new request and keeps the earlier unconfirmed sends.
A resend replaces every earlier Dispatch refusal for that recipient at the destination you send to.
**Discard** drops all the stopped or refused one-recipient sends from the open dialog.

**Send** stays where you pressed it while the message is on its way, and takes no second press.
If the server refuses the message, **Send** comes back with the error. If you select **Stop
trying** for a broadcast or for a comment to several recipients, the dialog says that Dispatch has
not confirmed it and that it may have been delivered (a broadcast) or posted (a comment), never
that it was not sent. **Send** with the same text then tries it again under its key, as **Retry**
does elsewhere. Once the server answers, the dialog shows where the message went, for each
recipient: sent, stored for later, failed with its error, or left out with its reason. It updates
as each delivery settles. **Done** closes the dialog and puts the focus back where you were: the
**New message** control, or the row you were on.

When you close the dialog without discarding, any stopped or refused one-recipient issue comments
appear in **Pending changes**. After a reload, it also shows stopped or refused broadcasts.
You can copy the text, retry or discard there.
For a direct message that stops or is refused, use **Retry** or **Discard** in the recipient's
session. Opening **New message** again does not reopen that draft.

## Answering an ask

An ask card holds the question and the answer. The Inbox page draws it in the right column, or
below 1024 px in place of the list. There, the card of an ask block also holds the document the
block is in. The drawer draws the card in the ask's own row.

![An ask card in the Inbox drawer, its row opened: the question, its two options and Other, a box for a question back, and Ask back.](/legion/media/dispatch/ask-card.png)

1. Read the question. The card's head names its kind and urgency. The byline above the question
   shows who asked and when. The head's **⋯** menu copies the ask's `dispatch://` reference and
   the asking session's ID, title and tmux target where it has them.
   Where the turn is not yours, a line under the question says whose it is.
2. Pick an option. When the ask allows more than one, the options are checkboxes. To answer in your
   own words, pick **Other** and type your answer; Other needs text.
   `1` to `9` pick an option too.
3. Add a note if you want. You can type context beside any option.
4. Choose **Answer**, or press `Ctrl+Enter` (`⌘Enter` on a Mac). `Enter` alone starts a new line.

The ask leaves the Inbox once your answer is saved, and so does its thread. **Approve** and
**Request changes**, on the card or on the document itself, and **Decline to answer** take the ask
and its thread out the same way. A reply to the ask keeps its thread in the Inbox. A later write by
somebody else in the thread puts the thread back, unread. The question, its options, and your
answer stay on the issue's Conversation tab.

The rewrite badge follows the time in the byline. The whole byline stays on one line when it
fits; otherwise its words wrap under the name, with the time and badge together. A rewrite
starting, failing or finishing does not move the question.

If the agent edits the question while you are answering, the card loads the new wording and keeps
your text and your pick, trimmed to the options the new wording still offers. When none of your
options is left and the box holds your text, **Answer** stays refused until you pick again or
change the text, so the edit never sends your answer in one press. If someone answered or closed
the ask before you, the card says so and offers no retry.

### The card's other actions

**Decline to answer** stands on the control line, with **Ask back** beside the card's action while that action reads **Answer**.
The card's action is the left half of a split button.
On an ask that offers options — a question with options, or an approval request whose card lists **Approve** and **Request changes** as choices — it reads **Ask back** until you pick an option, and **Answer** after.
On an ask with no options it reads **Answer**.
The chevron on its right opens the card's other actions, each with its key:

- **Rewrite** (`r`) asks Dispatch to rewrite the question for you ([Rewrite](#rewrite)).

- **Ask back** (`b`) sends what the answer box holds as a question back to the agent, in one press
  ([Ask back](#ask-back)). The menu holds it wherever the card's action reads **Answer**; where
  the action already reads **Ask back**, that press is the same send.

- **Hand this question to…** (`a`) hands the question to another person ([Whose asks you see](#whose-asks-you-see)).

- **Decline to answer** (`n`) closes the question with no answer, and the agent that asked decides without one.
  A note is optional.

- **Define selected words** (`d`) says what the words you selected in the question mean ([Define](#define)).

An approval request offers no Rewrite and no Decline.
The keys work while the card holds the focus, or while its row is selected in the Inbox.
Inside the answer box they type text.

### Rewrite

**Rewrite** asks Dispatch to write an open question again, for you, from what Dispatch holds on its issue.
When the session that asked has not ended and its host takes side questions, Dispatch first asks it one side question and waits up to a minute for the answer.
A badge after the time in the card header reads **Rewriting…** while Dispatch works, then **Rewritten** once the new wording is in place.
Press the badge, or `w`, to see the agent's own wording in place; the badge then reads **Original**, and a second press shows the rewrite again.

Dispatch keeps the agent's wording whenever a rewrite would lose what the question needs: its options, their order, a link, a picture or more than two thirds of its words.
It keeps it too when the agent changed, answered or closed the question meanwhile.
The badge then reads **Rewrite failed** and says why in its tooltip, and `r` tries again.
Rewrite and Define work only where the deployment gives them a model ([Running Dispatch](/legion/dispatch/running-dispatch/#rewrite-and-define)).

### Define

Select words of the question, or of a document, and choose **Define** on the bar that appears over them, or press `d`.
Dispatch shows what the words mean there, beside them, read from what it holds on the issue, with links to where it read it.
For words in a question, it also asks the agent that asked, where that agent is running and its host takes side questions.
The agent's answer appears beside the definition when it comes within a minute.

A definition changes nothing on the issue, and nobody else sees it.
Dispatch records it as your question about those words.

### Quote reply

Select words of a question, a comment, a reply or a message, and choose **Quote reply** on the bar that appears over them, or press `q`.
The words go into the box that answers them as a quote, with the cursor on the line under it.
The box's checks read only your own lines: a quote alone is no answer.

### Changing your answer

An answer you gave stays yours to change. Its card shows **Change answer**, to you and nobody
else. Choose it and the form opens with your current pick and note filled in; change them and
choose **Save answer**, or **Cancel** to keep the answer you had.
The first control has focus and is fully visible when the form opens.
Approvals have no Change answer: record a new review on the document instead.

The agent that asked receives the new answer as it received the first, with the answer it
replaces. Every earlier answer stays on the ask: the card reads `Changed <time>` and **Show 1
earlier answer** lists the earlier ones, oldest first. An ask block in a document shows the new
answer, which Dispatch keeps on the ask, not in the document's text.

If someone changed the answer after you opened the card, Dispatch keeps theirs and shows it, so
you can decide again from the current answer.

### Done

**Done**, at the end of the Inbox's head line (on a phone, the first row of **Inbox options**),
shows what you handled: every thread you dismissed and every ask you answered or replied to,
each once, newest first, each row saying how it got there (Dismissed, Answered, Replied,
Approved, Changes requested, Answer changed) and "In Inbox" where the Inbox lists it too. Press
**Done** again to go back to the Inbox. It keeps its existing `?show=done` address.
**Answered by you** opens the existing `/answers` page, with your answers and replies and
**Change answer** on an answer you can change. **Dismissed** (`?show=dismissed`) opens the
separate windowed Dismissed list; neither address redirects to local Done.

An ask opens as its card, with **Your answers and replies**: every answer and reply of yours on
it, newest first. An answer reads "current", "replaced" when you changed it later, or "no longer
current". **Change answer** on your current answer opens the card's form; after you save, the
record shows the new answer current and the old one replaced. A reply's line under it shows that
reply in the card's thread.

### Ask back

When you cannot answer yet, type what you need to know in the answer box.
On an ask that offers options, with no option picked, the card's action reads **Ask back**: one press, or `Ctrl+Enter`, sends it.
To answer in your own words instead, pick **Other** and type.
Everywhere else — on an ask with no options, and on an ask with options once you picked one — choose the control-line **Ask back** beside **Answer**, choose **Ask back** in the card's menu, or press `b`: each sends what the box holds at once, and the action goes on reading **Answer**.
Your question is posted as a reply on the ask.
The ask stays open and waits on the agent until it replies.
With the box empty, **Ask back** sends nothing and says why.
If Dispatch refuses your question back, or it was not confirmed, its words stay in the box and **Answer** refuses them until you send the question back, discard it on the card or in **Pending changes**, or change the words, so they never go out as your answer by mistake.
Use **Retry** while it is shown; if it is not shown after a reload, use **Ask back** to send the words again.

On an ask with no options, if you type a question and choose **Answer**, Dispatch checks first. It
offers **Ask back instead** and **Answer with it anyway**.

### Reply thread

An ask's replies read in the order you chose in **View → Thread order**: **Oldest first**, the
default, or **Newest first**. That order is the same for every thread in Dispatch — the Inbox,
the margin, a document's ask block, the Conversation tab.
The writing box and its buttons move together with that order.
In **Newest first**, the box and then its buttons sit above the newest reply.
In **Oldest first**, the replies come first, then the box and its buttons.

The root and the two newest replies always show. Older ones fold behind **Show N earlier
replies**, and **Show fewer replies** folds them back; a reply you have not read never folds.
After an ask is answered, resolved, retracted, declined or withdrawn, its thread still takes a
follow-up: write it in **Reply**; in the Conversation tab and in a live document's ask blocks,
choose **Write a reply** first. A closed issue's document shows an ask block's record only, with no
reply box, so a withdrawn ask, which only a closed issue has, takes its reply in the Conversation
tab. A reply you are still typing survives if its card remounts elsewhere, such as switching
margin tabs away and back, and if the ask is resolved while you type. If the ask opens again
before you send it, the card shows your text where the reply box was, for you to copy.

### Approvals

An agent can ask you to approve a document at a specific version.

In the right column the Inbox opens the document's latest version inside the request's card.
The state above it names each requested document and version. A partial request names what still
waits on you; an unread document is not claimed approved. Once all are known approved, the request
shows its lead document's chip. One press of **Approve**, under the thread, approves the whole
request at the versions shown; **Request changes** asks for a reason in the same note box.

If a document gets a new version after the column shows the request, Dispatch refuses the answer.
The column says nothing was approved. It offers the request again with the new versions.

For refusals from Dispatch, the card shows Dispatch's reason. A refusal for the form of The Spec
appears once and fills the request-for-changes reason, keeping your note. **Send request for
changes** sends those findings to the author.
After a form refusal, focus moves to the reason box in the card where you pressed **Approve**.
If you pressed the header's **Approve**, focus returns to that button.
This also applies when the page redraws the card or header.
Focus you moved elsewhere stays there.

Where you approved the document before, every block that changed since the version you approved is
marked, and **Next change** moves the column to the next one.

Where there is no second column the request is a card.
Its question is `Approve <document> (version N)?`, followed by the agent's summary of what that version proposes.
The card offers two fixed choices and no Other row:

- **Approve** approves that version.
- **Request changes** needs a reason, which goes back to the agent.

The card also names the document and the version it asks about as a link (everywhere except the
document's own margin, where you're already on it): opening the ask from the Inbox, the drawer, or
its `dispatch://.../ask/<id>` reference takes you to that document with the approve controls in
view, instead of the issue's Conversation turn. If the document has moved past the version the
request named, the link still opens the current document, and the card keeps saying which version
the request was for.

When you approved the document before, the card says so under the question:
`Approved at version N on <date> by <who>.` with a **Show diff** control. Pressing it shows what
changed between the version you approved and the one you are asked to approve, with every ask
block left out of both, so you read what changed outside the questions put to you. A first
request, on a document nobody has approved, shows neither.

Answering the request is the same review as the **Approve** and **Request changes** buttons on the
document itself. [Documents](/legion/dispatch/documents/#approvals) covers approval states and what
a later version does to an approval.

## How an ask reaches its agents

On a framed card, the asking agent's name opens its live view. The card's head **⋯** copies
the session's ID, title and tmux target. **Reaches N**, beside the answer controls, lists every
agent session that receives the ask's answer and replies, in two groups:

- **Followers.** The session that opened the ask, every session that replied to it, and any session
  someone added. Each follower receives the answer, edits, resolution, and every reply directly.
  **Unfollow** removes one, after you confirm.
- **Via issue subscription** (or **via document subscription**). Sessions subscribed to everything
  on the issue or document. **Unsubscribe** stops delivery to one, after you confirm. A session
  subscribed through a wider topic shows that topic and has no control.

Each row shows the session as Dispatch shows every agent: its name, which opens its live view, and
its [running mark](/legion/dispatch/agents/#how-dispatch-shows-an-agent). A session that reads
`unresponsive` — past its registration window, inside the gone horizon — still receives: the answer
is stored for it and arrives when it answers again, so do not unfollow it as ended. The list
updates as sessions follow and leave.

## Opening the Inbox as a drawer

You don't have to leave a page to answer an ask. The `i` key opens the Inbox as a drawer over
whatever page you're on, and so does a header button, which differs by screen width:

- **On a phone or a narrow window**, the sidebar collapses into a top header whose **Inbox**
  badge (or **Inbox N**, once something is waiting) opens the drawer instead of navigating.
- **On a wide screen**, the sidebar's **Inbox** link still navigates to the Inbox page and keeps
  its own count; a separate **Peek** button beside it, with no count of its own, opens the drawer
  instead.

The drawer holds no second column at any width. It opens one row at a time, as a card, and every
other row is the short row with its checkbox, as the list's rows are. A press on a closed row
opens it, and a press on the open row closes it again. The actions are the same:
answer, ask back, snooze, read a thread or open a row
without losing your place. The page underneath keeps its state, a half-typed message included,
so a reply you were drafting is still there when you close the drawer.

The drawer carries the same bar, with choices of its own. Its header holds the title, the search
box, **Done** and **Close**. Where its bar is narrower than 640 px, it holds the
switch, **Filter**, **More** with **View**, **Dismissed** and **Mark all read**, and
**New message** as its ✎ alone. It opens on your own work, and what you pick there changes the
drawer alone: the address of the page
underneath never moves. The **Search asks** box is the drawer's own in the same way: the drawer
keeps what you type there, and it narrows the drawer alone. The two settings that are yours
rather than the list's — the thread order and the bands you folded — are shared with the page,
since they belong to your browser.

`Escape` closes the drawer before it closes anything else behind it, and returns focus to the
button that opened it. Clicking outside the drawer closes it too. The button isn't offered on the
Inbox page itself, since the page already shows everything the drawer would.

## On a phone

On a phone, and in any window narrower than 1024 px, the Inbox page has one bar, 44 px tall, which
scrolls away with the list: **☰** for the navigation, **Inbox** with its count, **Inbox search**,
which opens the search box in the bar, **Inbox options**, which opens **Dismissed**, **Done**,
**Answered by you**, the **All** / **Blocked on you** switch, the five filter fields,
**Mark all read** and View's rows in a panel
over the list, and **New message** last as its filled icon. The options panel does not move the
list. `Escape` or a tap outside closes it. **Inbox options** shows the number of narrowings on
its icon, and each narrowing is the value of its own field inside it. The first row starts right
under the bar, and the first band has no heading over it, so it cannot be folded there; each row
still shows its priority and its issue or document. While the Inbox loads, or if it fails to
load, the Dispatch bar and its **Menu** stay at the top.

Each compact row is 56 px tall and has two lines in total. Its first line carries the author,
issue key or bounded project-document name, and age. Its second carries the question or reply.
The priority, urgency and approval marks stay with the row they describe.
A thread you have not read shows its words in bold. The opened card's head holds **Dismiss**
and its **⋯** holds **Copy reference**. A plain tap on the row's two lines opens it. A middle
click or modified click follows a link normally; the `o` key and links in the opened head
also keep navigation.

Tap a row to open it. One strip, 44 px tall, lies over the top of the item: **←** back to the
list, a question's kind with its mark and word, which document of an approval awaits you, the
item's issue on one line, and **‹** and **›** to the previous and next item.
The strip holds no **⋯**: the item's controls are in its card's own head under the strip:
**Priority**, **Assign to me**, **Snooze**, **Dismiss**, and **⋯** with **Open page** and
the copy button. An approval's **Approve** and **Request changes** stand under its document.
The strip slides away as you scroll down and comes back as you scroll up or move focus into it.
The item's words start right under the strip, also while the keyboard is up.
The keys reach the card's controls: `h` opens **Snooze**, `y` copies the reference, and `f`
opens the search box.

Under the question of an opened approval, the item shows the name and version of the one
document known to await you, or a count if several documents wait.
A request for one document shows its approval chip there; once every document in a larger
request is approved at its listed version, the item shows the lead document's chip instead.

The strip's controls always fit on the screen, down to 320 px, and no letter is drawn cut.
Where the line has no room for everything, the issue's title ends in an ellipsis, and the marks
beside it give way before the issue's key does: the key always stays whole. A question on a
project document has no issue, so its project and the document's name each shorten to their first
three characters and an ellipsis, as in "INF…", before the line gives way. No part of the strip
covers another part or a control. A screen reader still reads every word in full.

While rows are ticked, the 44 px selection bar replaces the Inbox's bar or the opened item's
strip at the top of the window, not at the foot.
The bar shows the selection count or **Every row selected**, and **✕** clears the selection.
On the list, **Snooze** and **Dismiss** are in the bar's line.
Over an opened item, the bar keeps **←**, **‹**, **›** and **⋯**, so you can still move to the
next item with rows ticked. Its **Snooze** and **Dismiss** actions are under **More selection
actions**. When an ask is ticked, `h` opens that menu at **Snooze**.
Choose **Select all** in **More selection actions** to tick every loaded row. The menu then
no longer offers **Select all**. On the list it disappears unless it has a **Snooze** notice.
Over an opened item, the menu then offers only **Snooze** and **Dismiss**.
Clearing the selection or unticking the last row restores the Inbox's bar or the item's strip.

The [keyboard shortcuts](/legion/dispatch/keyboard/#inbox) page lists the Inbox's keys.
