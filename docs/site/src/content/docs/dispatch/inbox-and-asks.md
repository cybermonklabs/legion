---
title: The Inbox and asks
description: How the Inbox lists your questions and threads, and how to answer, reply, snooze, and approve.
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

## Phone notifications

In **Settings → Phone notifications**, select **Notify me on this device** and allow notifications when the browser asks.
The setting is off until you turn it on, and you set it separately on each device.
On an iPhone or iPad, add Dispatch to the Home Screen and open it from there before turning on notifications.

A notification tells you that a new ask is waiting for you.
It shows the issue and the start of the question, which can be visible on your lock screen depending on your device settings.
Tap the notification to open the ask in Dispatch.
To stop notifications on this device, clear the checkbox in Settings.
Signing out on this device turns notifications off here.
If the session expires or is ended from another device, signing back in to the same account restores notifications.
If someone signs in to a different account on this device, notifications turn off.
Each person must opt in again, including the first person if they sign back in.
If Dispatch moved to a new address, opening the old app clears its displayed notifications.
Tap the link to open the new address.

## The two columns

From a window 1024 px wide or wider, the Inbox page is two columns. The left column lists
everything waiting for you, each as a short row: what kind of row it is, what it is about, when
it was last written in, and the issue or document it belongs to. The right column holds the row
you selected, whole.

An issue's row shows its approval state.
If the issue has approval steps, the row shows the first step that does not have current approval.
If all steps have current approval, it shows the last step.
The reading column shows all the steps, and a row with no issue has no approval mark.

![The Dispatch Inbox in two columns: the list of open questions and unread threads on the left, grouped by priority, and the selected question, an ask block, open on the right as a card with its document below it.](/legion/media/dispatch/inbox.png)

Drag the line between the two columns to change how wide each one is. It is also a slider: give
it the keyboard focus and the arrow keys move it one step at a time, and double-click it to put
it back where it started. Dispatch keeps the width you leave it at, in this browser.

What the right column shows follows the row:

- A question an agent wrote as an ask block opens as a card: the question, its options and the box
  to answer in, then the document the block sits in. The column opens at the card's head.
  In the card head's **More** (⋯), **Skip to the answer** brings the first option into view and
  puts the keyboard focus on it, and **Show in the document** brings the block itself into view.
- A request to approve a document opens as a card: the request, then that document's latest
  version. Its replies stand in the card's foot, which stays at the bottom of the column, above
  the note box, **Approve** and **Request changes**.
- A question anchored on a quote, and a question on no document, open as the card described in
  [Answering an ask](#answering-an-ask).
- A thread opens with its first message in the card and its replies in the card's foot, which
  stays at the bottom of the column, above the box to reply. A thread anchored in a document opens
  inside that document, under the text it is anchored to, and its replies and reply box stand in
  that same foot.

In the reading column, in an item opened on a phone and in an issue's Threads tab, one line stands
between an item's replies and its box. It shows the number of replies, and while they are folded,
who wrote the newest one, when, and its first words; press it to open or fold them. An item opens
with its replies open when the item and the rest of the foot leave at least 35 % of the column's
height free, and folded otherwise. When you open or fold them yourself, they stay that way for
that item, also after you go to another item and come back, until you reload the page or sign
out. Open replies take at most half of the column's height and scroll inside it. After you send a
reply, they open at it, and the item comes back open. Under **Oldest first**, replies that arrive
while you type in the box leave the open replies where they stand.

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

In a window narrower than 1024 px the Inbox page lists the same short rows, and opens nothing by
itself. Click a row, or focus it and press `Enter`, to open its question, document or thread in
place of the list. The card's head band holds the item's controls, with the rest under **More** (⋯).

**←** on the reading strip, the browser's **Back**, and `Escape` from the reading view go back
to the list at the row you opened. A screen reader names the strip button "Back to the Inbox
list". The opened row has no checkbox. Press `x` to mark it, or use its checkbox in the list.
Answering, snoozing or dismissing the row opens the next one, as the right column does.
After the last one you are back at the list. If the agent withdraws an item or somebody answers
it elsewhere while you read it, the list returns to where the row stood. It says "This item left
your Inbox." until your next key or click, or until the window is at least 1024 px wide.

The row you opened is in the address, so a link or a reload opens it again. The first row the
right column picks by itself at 1024 px is not one you opened: when the window narrows, the list
shows.

The [Inbox drawer](#opening-the-inbox-as-a-drawer), at any width, has no right column either: each
of its rows holds its own card, a question with its controls, a thread with its messages and
**Mark read**; **Dismiss** is in the card's head band and **Open page** in that head's **More** (⋯).

## How the list is ordered and grouped

Until you save a view of your own, the Inbox opens newest first, grouped by priority: one band per
priority, P0 at the top, rows whose issue has no priority last, and everything you snoozed in a
folded **Snoozed** band at the end.

A band draws 50 rows. Where it holds more, **Show more** under it draws the next 50.

**View**, near the end of the bar (an item of **More** where the bar is narrower than 640 px,
or in **Inbox options** on a phone), changes all of that:

- **Sort by**: **Newest first**, the default, or Priority, Urgency, Type, Project, or Assignee.
  Whichever you pick, rows that match on it are newest first within it.
- **Group by**: the same five fields, plus **Waiting on** and **None**. **None** is one list with
  no headings. A band is drawn only when it holds a row, and a snoozed ask is in **Snoozed**
  whatever you group by.
- **Thread order**: whether a thread's replies read **Oldest first**, the default, or **Newest
  first**. This choice is yours everywhere: it sets the order of every thread in Dispatch, not
  only the ones in the Inbox.

The sort and the grouping are part of the page's address, so a link carries the view you are
looking at. The thread order, the column width and the bands you folded are kept for your browser
instead.

### Waiting on

**Group by → Waiting on** bands the list by whose turn it is:

- **Waiting on you** holds the asks where it is a person's turn, and every thread, since a thread
  is waiting for you to read it.
- **Waiting on agents** holds the asks where an agent owes the next reply. Your own **Reply** on
  an open ask puts the ask here, and so does an agent's progress note.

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
count it. The switch is not shown in [Done](#done) or while the list is narrowed to one agent's
asks, and choosing either of those takes **Blocked on you** off.

**Filter**, after the switch, narrows the list by six fields: Priority, Urgency, Type, Project,
Labels and Assignee. Each opens a list you can search, and every value in it carries how many
rows it holds, counted inside what the other fields have already narrowed — so a value that
reads 3 has three rows behind it unless the search text hides them, and one that reads 0 has none:
picked alone in its field, it leaves the list empty.

Type offers five choices: Question, Decision, Approval, Threads and Check-ins.
An ask's thread keeps its ask type after the answer.
**Check-ins** holds the comment threads that carry a check-in.
**Threads** holds the other comment threads, an issue message's thread among them, and direct conversations with agents.
An address saved with the old types `comment`, `message`, `agent` or `reply` opens **Threads**.

**Labels** lists the labels of the issues in the list, and keeps the rows whose issue carries
every label you pick, compared without regard to case, as the project List and Board do
([Labels](/legion/dispatch/issues-and-projects/#labels)). A row with no issue, such as a
conversation with an agent, carries no label. Beside each label, the count is the rows that
carry it and every label already picked. The address holds each pick as its own `label=`.
[Done](#done) has no Labels field yet, and a `label=` in its address hides nothing there.

When the Inbox page's bar is at least 640 px wide, the values you pick appear as chips after **Filter · N**, and a **+N more** chip holds any that do not fit.
Use **Clear filters**, the × beside **Filter** on the wide bar, to remove all six field filters and any agent narrowing at once.
It leaves the search text, sort, grouping, view and switch as they are.
Below 640 px, and in the drawer at every width, the chips leave the bar, **Filter** shows their count on its icon, and **Clear filters** moves into **More** (in **Inbox options** on a phone).
At any width, open **Filter** to see every chip and remove one at a time with its ×.
Dispatch saves your field filters, sort, and grouping for your sign-in in this browser.
Opening the plain Inbox address restores that view, and the drawer uses the same choices.
Opening a shared Inbox address shows the view in the link and saves nothing.
A field filter, sort or grouping that you change there is saved as it then stands, and your other saved choices stay.
**Clear filters** clears your saved field filters too, and keeps your saved sort and grouping.
When your filters leave nothing to show and the search box is empty, the list says `Nothing matches these filters`, with its own **Clear filters** button under that line at every width.
With words in the search box, the list says `Nothing matches this text` instead, whatever filters are on, and has no **Clear filters** button under it.

A credential request is an agent asking you to let it use a secret, or a machine asking to start
agent sessions as you. Pending ones are listed under **Credential requests**, above the list.
A **Secret request** opens its page on the Secrets Broker in a new tab, where you approve or deny
it, signed in to the broker ([approve a request](/legion/broker/guides/approve-a-request/));
Dispatch itself decides no secret request. A **Machine login** links to Dispatch's machine-login page, where you
type the code the machine shows and approve or deny it
([log a machine in](/legion/broker/guides/log-a-machine-in/)). They count toward the sidebar's
**Inbox** number and **Blocked on you** like an ask that waits on you. A request whose deadline
passed before anybody decided it stays in the list, marked **Expired** with its deadline, with no
link, until you click **Dismiss**; nobody can decide it, so it counts toward neither number. The
Inbox says `Nothing needs you` only when your own list holds no ask and no credential request still
waiting on a decision; with a field filter on, or the assignee filter on someone else, it says
`Nothing matches these filters`, and with the assignee filter cleared, `Nothing needs anyone`. An
open Inbox picks up a new request, or one that is no longer pending, within moments on its own -
no reload needed.

The list does not move under a moving pointer. If the Inbox refreshes while your pointer travels
across it, the rows stay put until the pointer rests, leaves the list, or you click.

### Whose asks you see

Every ask waits on one person: its explicit recipient, else the assignee of its issue, else the
project's default assignee. Every project names a default assignee, so every ask reaches
somebody. The **Assignee** field inside
**Filter** picks whose asks the Inbox holds. Its button reads `Assignee · you` while it is on you, and
the list it opens offers **Unassigned** and everyone who has signed in to Dispatch. Pick as many
people as you like; the button then names the one you picked, or how many.

- If you have no saved view, the Inbox opens on your own asks.
- **Unassigned** holds the asks Dispatch names no person for, and there are none of those while
  every project names a default assignee, so it shows an empty list.
- Clear the filter to see every open ask.

The **Assign to me** button is on an ask Dispatch names no person for, so no ask carries it while
every project names a default assignee. Choosing it makes the issue yours, so the ask is in your
own list, and your counts, from then on. An ask on a project document belongs to no issue and
never has one.

To hand an open question to somebody else, choose **Hand this question to…** in the card's menu, or press `a`, and pick the person.
For a limited member, the API accepts themselves, the project owner, or someone who wrote,
acted, or was named on an item the member can read in that project. The web picker does not
list people for limited members.
An open question waits on its explicit recipient, named when it was asked or by a hand-on; without one it waits on the issue's assignee, or on the project's default assignee when nobody holds the issue or the question is on a project document.
Hand a question on and it leaves your list and joins theirs, wherever its issue goes after that; hand it back to the issue's assignee and it follows the issue again.
The card works the same wherever the question is drawn: the Inbox, the issue page and a document's margin.
Once the question waits on somebody else, the line under it reads, for example, `Waiting on bruno, handed on by dana 20 minutes ago`.

The filter is part of the page's address: one `?assignee=` value per person, each a login or the
word `unassigned`, so a link carries the list you are looking at. `?assignee=everyone` is the
cleared filter, and a shared address with no `assignee` is your own asks.

The header line between **Inbox** and **Done** holds the **Search asks** box. Type into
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
the Inbox narrowed to that agent's asks, under an `Asks from <agent>` chip that **Filter** counts
and lists at the top of its panel. Choose the chip's **×** to remove the narrowing, or the **↗**
beside it to open the agent's [live view](/legion/dispatch/agents/#the-live-view).

### Snooze

You can put off an ask instead of answering it now. Every ask has a **Snooze** control with four
choices, in the head band of its card:

| Choice | Comes back |
| --- | --- |
| Later today | In three hours, but never after the end of your day. |
| Tomorrow | At 09:00 tomorrow, in your own time zone. |
| Next week | At 09:00 next Monday, in your own time zone. |
| Until I clear it | Only when you end the snooze. |

A snoozed ask moves into the folded **Snoozed** band, which is there whatever you group the list
by. Open the band to see when each ask comes back and to end a snooze early. A snooze outranks
whose turn it is: an agent replying to a snoozed ask does not bring it back, and it does not
count toward the sidebar's **Inbox** number or **Blocked on you**. A comment thread, a message
thread and an agent message cannot be snoozed: each is read or it is not. The thread of an ask
you replied to offers **Snooze** while the ask is open and listed: it waits on you, or the
**Assignee** filter shows it. It snoozes the ask, and the thread's own row stays where it is
until you dismiss it. The thread of an ask that waits on somebody else or on nobody, and that the
filter does not show, offers no **Snooze**.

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
filter or the search hides are not in it; in [Done](#done) it runs over every row Done has
loaded. A second shift-click from the same row gives its own range, and the rows of the
first it leaves out go back to how they stood. After **Select all** or **Clear selection** the
next shift-click ticks or unticks its own row alone, which the range then runs from. From the
keyboard, `Shift+X` takes the same range to the row the right column is showing (to the focused
row where there is no second column, and in the Inbox drawer), and `Shift+J` and `Shift+K` move
to the next or previous row and take it there; with no row to run from, they only move. A
shift-click selects no text on the page.

## Replies and agent messages

Some rows in the Inbox are threads rather than open questions:

- A thread you wrote in — an ask or a comment thread, an issue message's thread among them — that
  somebody else has written in too, whether you have read it or not.
  An ask's thread keeps its type: **Question**, **Decision** or **Approval**.
  A comment thread is under **Threads**.

- A direct post you sent an agent session is also under **Threads** when the session has
  answered, including a post it took as a turn of its live conversation.
  A post starting with `/` or `!` that the session took as a turn is not an Agent row:
  its command output is in the live conversation.

A thread row shows what the thread is about, who it belongs to, and when it was last written in,
with a dot while it holds something you have not read. Open the row and the thread is drawn
whole: every message, each one you have not read marked with a dot, and the box to reply at the end.
A reply you write here goes exactly where one written on the thread's own page goes.

Reading a thread marks it read and leaves its row in place.
**Mark all read**, in the bar's **More** (⋯) or in **Inbox options** on a phone, marks every thread the filtered list shows.
With **Threads** selected under **Type**, it leaves every ask's thread unread.
It is not offered while **Labels** narrows the list: the mark it sends names no labels, so it would mark threads the list does not show.
The marks change at once.
If the server refuses the request, the marks come back and the line under the bar says `Nothing was marked read.`
A reply that arrived after the list loaded stays unread.

Replying to a thread keeps it in your Inbox: its row stays where it is, drawn as read.
An answer, an approval, a request for changes or a decline takes the ask and its thread out of
your Inbox, and out of nobody else's.
A new write by somebody else in a thread you took part in puts it back in your Inbox, unread, also
the thread of an ask you answered.

To remove a thread, choose **Dismiss** in the head band of its card, or on its row in the list.
Press `e` to dismiss the current row.
If you select several rows, the selection bar dismisses them together.
An open question has no **Dismiss** control: answer or snooze it instead.

What you dismissed is in [Done](#done), newest handled first.
The view loads the next page when you scroll near the end of the rows it has loaded.
You can also choose **Show more** to load the next page.
Choose **Move to Inbox** to put a thread back.
A new reply from somebody else brings the thread back unread.
Your reply from Done leaves the thread there.

When **Dismiss**, **Snooze**, or **Move to Inbox** on the selection bar removes rows, keyboard focus moves to the row after the last one you acted on.
If no row follows, focus moves to the nearest row before it that you did not act on.
If no row remains, focus moves to the empty message.
**Clear selection** returns focus to the last checkbox you marked if its row is still listed.

The address `/replies` opens the Inbox with **Threads** selected.

In the drawer each thread row is a card: **Mark read** at its foot, **Dismiss** in its head band,
and **Open page**, which goes to the thread's own page, in the head's **More** (⋯).

## Done

**Done** lists what you have dealt with: the threads you dismissed, and the asks you answered or replied to, approvals included, whatever has become of them since.
An ask's thread is the ask itself, so an ask you answered and whose thread you dismissed is one row.
The newest thing you did comes first.
When two actions have the same timestamp, their ask or thread identifiers decide the order, in descending byte order.
This is the same order the dismissed-thread pages use, independent of the browser's locale.
Done draws its rows and its right column as the Inbox draws them: the card's head band holds the item's controls.

**Done** is a button at the end of the header line, after the search box.
In the [drawer](#opening-the-inbox-as-a-drawer) it is in the header, before **Close**, and on a phone it is the first control of **Inbox options**, and the phone bar's title then reads **Done**.
It stays pressed while Done shows; press it again to go back to the Inbox.
Done is in the address as `?show=done`.
A link to `?show=dismissed`, the earlier Dismissed view, and to `/answers`, the earlier **Answered by you** page, opens Done.

A dismissed thread is a thread row, with **Move to Inbox** in place of **Dismiss**.
A row of an ask you answered shows the question, and under it how you dealt with it and the issue or document it belongs to: **Answered**, **Approved**, **Answer changed**, **Changes requested**, **Replied**, or **Dismissed** when you dismissed its thread after your last answer.
The issue or document is a link to that issue or document; `o` on the row opens the ask's own page.
An answer an agent gave for you, through one of your personal tokens that holds the `approve` scope, says so instead: `<agent> answered through your token` (`approved` or `requested changes` for an approval), where `<agent>` is the session that used the token, or the token's name.
An answer made through a token without `approve` reads **Answered**, as your own does.

Under those two lines the row has its own line of controls:

- **Agree** marks your current answer as one you agree with, and reads **✓ Agreed** while the mark stands; press it again to take the mark off.
  The mark belongs to that one answer.
  When the answer changes, the mark stays on the old answer, the row shows **Agree** again for the new one, and the old mark can no longer be taken off.
  The owner proxy reads these marks, and a changed answer, as what you agree and disagree with.
  A mark records whether an agent made it: a mark made for you through one of your personal tokens, such as the owner proxy's, or through a session you signed in with `dispatch login` is the agent's, not yours.
  Only the mark you make here in the browser counts as your agreement: an agent's mark draws no **✓ Agreed**, and **Agree** pressed over it makes the mark yours.
  An agent never replaces or takes off a mark you made.
  **Agree** is shown only while your newest answer is the ask's current answer.
  If Dispatch cannot load your marks, Done says `Could not load your Agree marks:` and why, and **Agree** takes no press until they load.
- **Change answer** opens the ask's card with your answer in its form, without leaving the list ([Changing your answer](#changing-your-answer)).
  From 1024 px the card opens in the right column. Below 1024 px the row opens in place of the
  list. In the drawer the card opens in the row.
  After **Save answer** the row stays where it was and reads **Answer changed**.
- Where Dispatch takes no change, the reason stands in its place: `An approval request's answer can't be changed`, `Closed, so it can't be changed`, `Taken back: answer it again from the Inbox` while the ask you took your answer back from is open, `Open again: answer it from the Inbox`, or `Changed since` when a later answer replaced yours.

A row of an ask you only replied on has neither control.
On the row you are on, `a` presses **Agree** and `r` presses **Change answer**, and `Tab` reaches both.

The right column of an answered ask holds the ask's card. Its head band names the issue or document the ask belongs to, with **Move to Inbox** while its thread is dismissed, and its **More** (⋯) holds **Open page**, which goes to the ask's own page, and **Copy reference**.
The card says your answer in one band under the question: who answered and what, such as `You approved`, `You chose Ship` or `You chose 2 of 4`, with the chosen option's instruction and your note under it. When you chose several options, they stand in the band as a list. The time, **Change answer** and **Take back answer** stand at the right of the first line, or on the band's last line when the card is narrow. Under the band, **Not chosen** heads the other options, each with its instruction. While the card shows your answer, its head band says no Approved, Changes requested or Answered.
**Agree** and then **Your answers and replies** come last in the card, above its foot; the second lists every answer and reply you gave on the ask, newest first.
The card leaves that list out when it would only repeat the result: one current answer, which the card shows, and which no agent gave through a token of yours that holds `approve`.
While the ask's thread is dismissed, the column shows that thread, as the Inbox shows an ask's thread: the card with its replies, and for a decision block's ask, the document under the card.
**Change answer** puts the card's form there until you save or cancel.
Each answer and reply shows what you picked and wrote, or your reply, who made it and when.
The ask's current answer reads `current`, an answer you replaced since reads **Changed since**, also after the ask was closed or opened again, an answer you took back reads `taken back`, and the answer your mark is on reads **✓ Agreed**.

In the drawer an answered ask is the ask's card, with **Change answer** and **Take back answer** after the time in its result, **Agree** and **Your answers and replies** at its end, and **Open page** in its head's **More** (⋯).
While its thread is dismissed, the card shows the thread in place of the ask's card, with **Move to Inbox** in its head band, **Open page** in its **More** (⋯), and **Mark read** at its foot.

In Done, **Filter** has one more field, **Answered by**: **An agent, through your token** keeps the asks whose newest answer an agent gave through a token of yours that holds `approve`, and **You** keeps the rest.
Either choice leaves out the dismissed threads and the asks you only replied on.
It is in the address as `?answered_by=agent` or `?answered_by=you`.
**Assignee** reads an answered ask as yours, so the default **you** keeps every one; with only other people picked, it keeps the answered asks that wait on one of them now.

Done reads its rows a page at a time; **Show more** at the end of the list reads the next page.
When a filter or the search leaves nothing in what Done has loaded while a page is still to read, Done reads `Nothing matches in what is loaded`, with **Show more** under it.
With nothing in it, Done reads `Nothing here yet. The threads you dismiss and the asks you answer come here.`

## Writing to agents

You can write to one or more agent sessions from the Inbox, as you can from the Agents page.
Press `n`, or **New message**, the filled button at the end of the bar (its ✎ alone on a phone,
in the Inbox drawer, or where the bar is narrower than 640 px). The Inbox drawer has both too.
The dialog sends through the same requests as the Agents page.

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
thread, which appears under **Threads**. References in a broadcast's text do not add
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
recipient: sent, stored for later, failed with its reason and when Dispatch tried it, or left out
with its reason. It updates as each delivery settles. **Done** closes the dialog and puts the focus
back where you were: the **New message** control, or the row you were on.

When you close the dialog without discarding, any stopped or refused one-recipient issue comments
appear in **Pending changes**. After a reload, it also shows stopped or refused broadcasts.
You can copy the text, retry or discard there.
For a direct message that stops or is refused, use **Retry** or **Discard** in the recipient's
session. Opening **New message** again does not reopen that draft.

## Answering an ask

An ask card holds the question and the answer. The Inbox page draws it in the right column, or
below 1024 px in place of the list; for an ask block, the document the block sits in follows the
card. A document draws it in the ask block itself, and the drawer draws it in the ask's own row.

![An ask card in the Inbox drawer: the question, its two options and Other, the box, Reply, and Answer.](/legion/media/dispatch/ask-card.png)

1. Read the question. In the Inbox, the head band above it holds the issue with its priority, the
   ask's urgency and state, and the card's actions, with the kind of ask at its right and **Copy
   reference** in its **More** (⋯); below 1024 px the strip over the item holds the issue instead.
   The line under the band says who asked and when. The issue page's **Threads** tab draws the same
   head without the issue. On the issue page's other tabs and in a document, one line above the
   question holds the kind of ask, who asked and when, and the copy button at its end copies the
   ask's `dispatch://` reference. The question uses the full width of the card.
   Where the turn is not yours, a line under the question says whose it is.
2. Pick an option. When the ask allows more than one, the options are checkboxes. To answer in your
   own words, pick **Other** and type your answer; Other needs text.
   `1` to `9` pick an option too.
3. Add a note if you want. You can type context beside any option.
4. Choose **Answer**, or press `Ctrl+Shift+Enter` (`⌘⇧Enter` on a Mac). **Answer** needs a pick
   on an ask with options, and words on an ask without them. `Enter` alone starts a new line.

Your words become the answer only when you choose **Answer**. **Reply** beside it, and
`Ctrl+Enter` (`⌘Enter` on a Mac) in the box, post the words as a reply on the ask and record no
answer, on every kind of ask and whatever you picked ([Reply](#reply)). Two forms you open on
purpose send with `Ctrl+Enter` instead: **Change answer** saves your changed answer, and in the
Inbox's reading column an approval's **Request changes** sends the request for changes.

The ask leaves the Inbox once your answer is saved, and so does its thread. **Approve** and
**Request changes**, on the card or on the document itself, and **Decline to answer** take the ask
and its thread out the same way. A reply to the ask keeps its thread in the Inbox. A later write by
somebody else in the thread puts the thread back, unread. The question, its options, and your
answer stay on the issue's Conversation tab.

If the agent edits the question while you are answering, the card loads the new wording and keeps
your text and your pick, trimmed to the options the new wording still offers. When none of your
options is left and the box holds your text, **Answer** stays refused until you pick again or
change the text, so the edit never sends your answer in one press. If someone answered or closed
the ask before you, the card says so and offers no retry.

Where Dispatch refuses an answer or a reply for any other reason, the card gives
Dispatch's reason and keeps your pick and your text, with **Retry** where sending the same words
again can work.

In the Inbox's right column, an ask written in a document opens with that document under its
question. If Dispatch cannot read the document, the card says it could not open it, with **Retry**,
and still takes your answer.

### The card's other actions

The card's foot holds **Reply** and, beside it, **Answer**.
An approval opened in the Inbox's reading column is the exception: its foot holds **Reply**, **Approve** and **Request changes** as separate buttons, and the chevron beside **Reply** opens the menu alone.
The chevron on the right half of **Answer** opens every other action of the card, each with its key:

- **Rewrite** (`r`) asks Dispatch to rewrite the question for you ([Rewrite](#rewrite)).

- **Rewrite with instructions…** (`Shift+R`) opens a box above the question for how to rewrite it
  ([Rewrite with instructions](#rewrite-with-instructions)).

- **Hand this question to…** (`a`) hands the question to another person ([Whose asks you see](#whose-asks-you-see)).

- **Decline to answer** (`n`) closes the question with no answer, and the agent that asked decides without one.
  A note is optional. On an Inbox card it is also a button in the card's foot.

- **Define selected words** (`d`) says what the words you selected in the question mean ([Define](#define)).

An approval request offers no Rewrite, no Rewrite with instructions… and no Decline.
The keys work while the card holds the focus, or while its row is selected in the Inbox.
`b` is **Reply** there.
Inside the answer box they type text.

### Rewrite

**Rewrite** asks Dispatch to write an open question again, for you, from what Dispatch holds on its issue.
When the session that asked has not ended and its host takes side questions, Dispatch first asks it one side question and waits up to a minute for the answer.
A badge after the time reads **Rewriting…** while Dispatch works, then **Rewritten** once the new wording is in place.
Press the badge, or `w`, to see the agent's own wording in place; the badge then reads **Original**, and a second press shows the rewrite again.

Dispatch keeps the agent's wording whenever a rewrite would lose what the question needs: its options, their order, a link, a picture or more than two thirds of its words.
It keeps it too when the agent changed, answered or closed the question meanwhile.
The badge then reads **Rewrite failed** and says why in its tooltip, and `r` tries again.
On an Inbox card, a press on a badge that gives a reason opens a panel with that reason and the badge's action, such as **Try again (r)** or **Show the original wording (w)**.
Rewrite and Define work only where the deployment gives them a model ([Running Dispatch](/legion/dispatch/running-dispatch/#rewrite-and-define)).

### Rewrite with instructions

**Rewrite with instructions…** (`Shift+R`) opens a box between the card's header and the question, with the cursor in it.
In a document's decision block the box stands under the block's header, above the question the document holds.
Type how to rewrite the question, such as "shorter, and keep the term lease mirror", and press `Enter`; `Shift+Enter` adds a line.
Or press one of the ready choices: **Shorter**, **Plainer** or **More detail**.
The box closes, the focus goes back to the card's menu that holds Rewrite, and the rewrite runs as a [Rewrite](#rewrite) does, following your instructions.
`Escape` closes it with nothing sent and gives the focus back to that menu; a press outside the box closes it too.
The box keeps what you typed for its next opening.
Instructions hold at most 2,000 characters; past 1,800 the box shows the count.
If another rewrite of the question already runs, the box stays open with your instructions and says **A rewrite is running**; press `Enter` again when it ends.

Instructions change the words, the length, the order, the language and the emphasis of the question.
They add no fact that the issue's record does not hold.
They change nothing that a rewrite keeps: each option's label, the number and order of the options, a first line of 12 words or fewer, each `Ref:` line, each picture and each link.
When the rewrite breaks one of these, the badge reads **Rewrite failed**, its tooltip names the rule and what the rewrite changed, and a press on the badge, or `Shift+R`, opens the box again with your instructions selected; on an Inbox card the press opens the badge's panel, where **Change the instructions (Shift+R)** opens the box.
When the rewrite keeps the question as a rule says instead, the badge reads **Rewritten**, and its tooltip names the rule first.
Except on an Inbox card, on a screen narrower than 1,280 pixels, such as a phone, the rule stands on a line under the badge; an Inbox card shows it in the badge's panel at every width.
`r` still rewrites with no instructions.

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
choose **Save answer**, or **Cancel** to keep the answer you had. Approvals have no Change answer:
record a new review on the document instead.

The agent that asked receives the new answer as it received the first, with the answer it
replaces. Every earlier answer stays on the ask: the card reads `Changed <time>` and **Show 1
earlier answer** lists the earlier ones, oldest first. An ask block in a document shows the new
answer, which Dispatch keeps on the ask, not in the document's text.

If someone changed the answer after you opened the card, Dispatch keeps theirs and shows it, so
you can decide again from the current answer.

An answer you gave can also be changed from its row in [Done](#done).

### Taking back your answer

An answer you sent by mistake can be taken back.
Under your answer, beside **Change answer**, the card shows **Take back answer**, to you and nobody else.
The **Change answer** form shows it too, after **Cancel**.
One press opens the ask again, with no option picked and the words you wrote back in the box, and the focus on the first option.
In the Conversation tab's tree, open your answer's row with **Edit** or `e` and press **Take back answer**:
the answer's row goes, and the question's row opens its answer box with your words and the focus in it.
An answer to an approval request can be taken back too: under your **Approve** the card shows **Take back approval**, and under your **Request changes** it shows **Take back change request**.
The request opens again with neither **Approve** nor **Request changes** chosen, and the note you wrote back in the box.
Where the tree holds the request, **Edit** or `e` on your answer's row opens only that take-back and **Cancel**.
The review your answer recorded no longer counts, nor does an approval Dispatch carried forward from it to a later version: the document's chip reads `Awaiting approval` again ([Approvals](/legion/dispatch/documents/#approvals)).
What the agent did while your approval stood stays done.

The agent that asked receives the ask opened again, with the answer you took back.
The ask is back under **Waiting on you** in the Inbox of the person it asks: yours, when it asks you.
The answer stays on the ask, marked taken back:
the card reads **Answer taken back** and the time, the issue's history and Activity say you took back the answer, and Done and your answer list mark it `taken back`.
The card keeps that answer in its history after the agent closes the ask.
You can then answer again, press **Reply**, or leave the ask open.
An answer you give after taking one back reads `Answered again <time>` in the card, not `Changed <time>`.

If the agent closed the ask, or someone changed the answer, after you opened the card, Dispatch takes nothing back and says why.

### Reply

When you cannot answer yet, type what you need to know in the box and press **Reply**, or
`Ctrl+Enter` (`⌘Enter` on a Mac), or `b` while the card holds the focus outside the box.
Your words are posted as a reply on the ask, and no answer is recorded, whatever option you picked.
The ask stays open and waits on the agent until it replies.
With the box empty, **Reply** sends nothing and says why.
If Dispatch refuses your reply, or it was not confirmed, its words stay in the box and **Answer** refuses them until you send the reply, discard it on the card or in **Pending changes**, or change the words, so they never go out as your answer by mistake.
Use **Retry** while it is shown; if it is not shown after a reload, press **Reply** to send the words again.

On an ask with no options, if you type a question and choose **Answer**, Dispatch checks first. It
offers **Reply instead** and **Answer with it anyway**.

A pick you did not mean can be cleared before you answer.
On an ask where only one option can be picked, **Clear selection** stands under the options once you pick one.
Press it and no option is picked, and the focus goes back to the first option.
The **Change answer** form has no **Clear selection**: use **Take back answer** there to remove your answer.
On an ask where several options can be picked, press a picked option again to clear it.

### Reply thread

An ask's replies read in the order you chose in **View → Thread order**: **Oldest first**, the
default, or **Newest first**. That order is the same for every thread in Dispatch — the Inbox,
the margin, a document's ask block, the Conversation tab — and the reply box sits next to the
newest message, so it is under the root in **Newest first** and at the end in **Oldest first**.
In the Inbox's reading column, in an item opened on a phone and in an issue's Threads tab, the
replies stand above the reply box in either order, and the foot has no order button. On a card
elsewhere, such as in the Inbox drawer, with two or more replies, the button beside **N replies**
switches the order too.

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

In the right column the Inbox opens the request as a card holding the document's latest version.
The card lists each document in the request and its version. It shows **Approved** or **Awaiting approval** once it
knows the document's state. With two or more documents, a tab for each picks the one shown, and the
card opens on the first that awaits approval. **Version N** picks another version of the document
shown; if Dispatch cannot read a document or a version you open, the card says which it could not
open, with **Retry**, and keeps the document it showed.
A later read that fails for a passing reason changes nothing; one that Dispatch refuses says so, with **Retry**, above the document it showed.
One press of **Approve** answers the whole request
at the revision shown. It approves each document at its listed version. **Request changes**, beside
**Approve** in the card's foot, answers the whole request too: it turns the box into **Reason
(required)**, with **Cancel** and **Send request for changes**. Otherwise the box reads **Note
(optional)**, and **Approve** sends what it holds with the approval. When every document of the
request is already approved, the foot offers neither **Approve** nor **Request changes**, only
**Reply**.

If a document gets a new version after the column shows the request, Dispatch refuses the answer.
The column says nothing was approved. It offers the request again with the new versions.
Until the column draws the version the request now names, **Approve** and **Send request for changes** wait, and the foot says which version you are reading and which one the request names.
If the Inbox cannot read its list again, they take a press again.

For other refusals from Dispatch, you see Dispatch's reason in the card's foot, under
**Approve**. Where Dispatch refuses **Approve** because of the form of The Spec, **Request
changes** opens with that reason filled in.

Where a person approved an earlier version of the document shown, every block that changed since is
marked, a line over the text counts the changes and names who approved that version, and **Next
change** moves the column to the next one. When you pick a version older than the approved one, the
line counts its differences from the approved version.

In the drawer, on the issue page and in a document's margin the request is a card with no reading column of its own.
Its question is `Approve <document> (version N)?`, followed by the agent's summary of what that version proposes.
The card offers two fixed choices and no Other row:

- **Approve** approves that version.
- **Request changes** needs a reason, which goes back to the agent.

The card also names each document and the version it asks about as a link (everywhere except the
document's own margin, where you're already on it): opening the ask from the Inbox, the drawer, or
its `dispatch://.../ask/<id>` reference takes you to that document with the approve controls in
view, instead of the issue's Conversation turn. If the document has moved past the version the
request named, the link opens the version the request named (`?v=N`), where the approval buttons
are unavailable, and the card keeps saying which version the request was for.

When you approved the document before, the card says so under the question:
`Approved at version N on <date> by <who>.` with a **Show diff** control. Pressing it shows what
changed between the version you approved and the one you are asked to approve, with every ask
block left out of both, so you read what changed outside the questions put to you. A first
request, on a document nobody has approved, shows neither.

Once you answer, the card in the Inbox, the Threads pane, the drawer and Done says the result in one
band, such as `You approved` beside `spec.md v2 and verification.md v1` and the time, with each
document a link to that version, and the reason inside it when you requested changes. Both choices
and their instructions stay under the band, with a tick on yours. The question stays where it was.
Beside the time, **Take back approval** or **Take back change request** opens the request again ([Taking back your answer](#taking-back-your-answer)).

Answering the request is the same review as the **Approve** and **Request changes** buttons on the
document itself. [Documents](/legion/dispatch/documents/#approvals) covers approval states and what
a later version does to an approval.

## How an ask reaches its agents

On an Inbox card the asking agent's name opens its live view, **More** (⋯) in the card's head copies the session's ID, and its title and tmux target where it has them, and **Reaches N** stands in the card's foot.
On a card in a document the agent's name opens a panel that holds all three.
**Reaches N** lists every agent session that receives this ask's answer and replies, in two groups:

- **Followers.** The session that opened the ask, every session that replied to it, and any session
  someone added. Each follower receives the answer, edits, resolution, and every reply directly.
  **Unfollow** removes one, after you confirm.
- **Via issue subscription** (or **via document subscription**). Sessions subscribed to everything
  on the issue or document. **Unsubscribe** asks the agent's program to end the subscription, after
  you confirm. The session moves to the front of this group and reads **Unsubscribe requested** in
  place of the button until its program reports that it ended the subscription, or until Envoy no
  longer knows the session. Until the report the answer and replies can still reach it. A session
  that also follows a wider topic, such as every issue of the project, still gets them after the
  report. A session that also follows the ask is listed under **Followers** alone, without this
  mark. [The issue's header](/legion/dispatch/issues-and-projects/#the-header) says what to do when
  a request stays. A session subscribed only through a wider topic shows that topic and has no
  control.

Each row shows the session as Dispatch shows every agent: its name, which opens its live view, and
its [running mark](/legion/dispatch/agents/#how-dispatch-shows-an-agent). A session that reads
`unresponsive` — past its registration window, inside the gone horizon — still receives: the answer
is stored for it and arrives when it answers again, so do not unfollow it as ended. The list
updates as sessions follow and leave. It leaves out a session that you may not see, such as an agent
that works in a private project that is hidden from you; the answer and replies still reach that
session.

## Opening the Inbox as a drawer

You don't have to leave a page to answer an ask. The `i` key opens the Inbox as a drawer over
whatever page you're on, and so does a **Peek** button, whose place differs by screen width:

- **On a phone or a narrow window**, the sidebar collapses into a top header. **Peek** stands there
  beside the **Inbox** badge (or **Inbox N**, once something is waiting), which opens the Inbox page.
- **On a wide screen**, the sidebar's **Inbox** link still navigates to the Inbox page and shows
  its own count. Point at it or focus it, and a **Peek** button takes the count's place; it opens
  the drawer instead. On a touch screen **Peek** always shows beside the count.

The drawer holds no second column at any width: every row is a card. The actions are the same:
answer, reply, snooze, read a thread or open a row
without losing your place. The page underneath keeps its state, a half-typed message included,
so a reply you were drafting is still there when you close the drawer.

The drawer carries the same bar, in its narrow form at every width: the switch, **Filter**,
**More** with **View**, **Mark all read** and, while a filter is on, **Clear filters**, and
**New message** as its ✎ alone. The drawer's header holds the title, the search box, **Done** and
**Close**. The drawer opens on your saved view,
and the filters, sort and grouping you pick there are saved for the Inbox page too. The address of
the page underneath never moves. The **Search asks** box is the drawer's own: the drawer keeps what
you type there, and it narrows the drawer alone. The thread order and the bands you folded are
shared with the page as well, since they belong to your browser.

With the focus inside a card, such as in a thread's reply box or on its **Send**, `Escape` goes
back to the card's row, and the words stay in the box. From the row, `Escape` leaves the row. The
next `Escape` closes the drawer before it closes anything else behind it, and returns focus to the
button that opened it. Clicking outside the drawer closes it too. The button isn't offered on the
Inbox page itself, since the page already shows everything the drawer would.

## On a phone

Below 1024 px the Inbox page has one bar, 44 px tall, which scrolls away with the list: **☰** for
the navigation, **Inbox** with its count, **Inbox search**, which opens the search box in the bar,
**Inbox options**, which opens **Done**, the **All** / **Blocked on you** switch, **Filter**,
**Mark all read**, **View** and, while a filter is on, **More** holding **Clear filters**, in a
panel over the list, and **New message** last
as its filled icon. The options panel does not move the list. `Escape` or a tap outside closes
it. **Inbox options** shows the number of narrowings on its icon, and the chips are inside
**Filter**. The first row starts right under the bar, and the first band has no heading over it,
so it cannot be folded there; each row still shows its priority
and its issue or document. While the Inbox loads, or if it fails to load, the Dispatch bar and its
**Menu** stay at the top.

Each row says who wrote, what it is about and what they wrote: a question names who asked on its
first line and shows the first two lines of the question under its issue or document, and a
thread shows its subject and, under its issue, who replied.

Tap a row to open it.
One strip, 44 px tall, lies over the top of the item: **←** back to the list, the item's title on one line, and **‹** and **›** to the previous and the next item.
The item's own controls are in its card: **Priority**, **Snooze** and **Dismiss** in the head band, **Assign to me**, **Open page**, **Reviews** and **Copy reference** in the head's **⋯** (More), and **Approve** and **Request changes** in the foot of an approval.
Swipe left across an open item to read the next one, or right to read the previous one.
An ask's card shows its urgency as a word in its head band, open or settled, and the strip shows none.
The strip slides away as you scroll the item down and comes back as you scroll up, or as you move the focus into it.
The item's words start right under the strip, also while the keyboard is up.
`h` moves the focus to **Snooze** in the card's head band, and `y` copies the ask's reference from its card. To search, go back to the list and press `f`.

Under the question of an opened approval, the card lists each document of the request with its
version.
The card's approval line shows the request's state as a pill — **Awaiting approval**, or
**Approved** with its version — and **Reviews**, in the head's **⋯** (More), opens the document's reviews.

The strip's controls always fit on the screen, down to 320 px, and no letter is drawn cut.
Where the line has no room for everything, the item's issue gives way: its title, then
its key, each ending in an ellipsis, down to the key's first three characters, as in "INF…".
A key of five characters or fewer, such as "TSK-4", stays whole at this step.
Where the line still has no room, even a short key ends in an ellipsis after fewer characters,
down to its first character, as in "W…". No part of the strip covers another part or a control.
A screen reader still reads every word in full.

While rows are ticked, the 44 px selection bar replaces the Inbox's bar or the opened item's
strip at the top of the window, not at the foot.
The bar shows the selection count or **Every row selected**, and **✕** clears the selection.
On the list, **Snooze** and **Dismiss** are in the bar's line.
Over an opened item, the bar keeps **←**, **‹** and **›**, so you can still move to the
next item with rows ticked; the item's own controls stay in its card. Its **Snooze** and **Dismiss** actions are under **More selection
actions**. When an ask is ticked, `h` opens that menu at **Snooze**.
Choose **Select all** in **More selection actions** to tick every loaded row. The menu then
no longer offers **Select all**. On the list it disappears unless it has a **Snooze** notice.
Over an opened item, the menu then offers only **Snooze** and **Dismiss**.
Clearing the selection or unticking the last row restores the Inbox's bar or the item's strip.

The [keyboard shortcuts](/legion/dispatch/keyboard/#inbox) page lists the Inbox's keys.
