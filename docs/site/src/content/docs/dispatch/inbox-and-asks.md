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

From a window 1280 px wide or wider, the Inbox page is two columns. The left column lists
everything waiting for you, each as a short row: what kind of row it is, what it is about, when
it was last written in, and the issue or document it belongs to. The right column holds the row
you selected, whole.

![The Dispatch Inbox in two columns: the list of open questions and unread threads on the left, grouped by priority, and the selected question, a decision block, open in its own document on the right.](/legion/media/dispatch/inbox.png)

Drag the line between the two columns to change how wide each one is. It is also a slider: give
it the keyboard focus and the arrow keys move it one step at a time, and double-click it to put
it back where it started. Dispatch keeps the width you leave it at, in this browser.

What the right column shows follows the row:

- A question an agent wrote as a decision block opens as its own document, at the section the
  block sits in. **Skip to the answer** brings the block itself into view.
- A request to approve a document opens as that document's latest version, with **Approve** and
  **Request changes** at the head of the column.
- A question anchored on a quote, and a question on no document, open as the card described in
  [Answering an ask](#answering-an-ask).
- A thread opens whole — every message in it, and the box to reply at the end. A thread anchored
  in a document opens inside that document, under the text it is anchored to.

The Inbox selects its first row when it opens. Click a row to select it, or press `j` or `k`.
The arrow keys do the same while the focus is in the list. The selected row is in the page's
address as `?item=<id>`, so a link or a reload keeps your place. A question the agent withdraws,
or that somebody answers elsewhere, leaves the list at once, and the next row is selected.

Three things stay in the column until you select another row: a question you had typed an answer
into, which is shown closed with your text to copy; a question whose answer you sent and the
server has not decided yet; and a thread you have just read, which is drawn as read where it
stands rather than disappearing under you.

## Below 1280 px

In a window narrower than 1280 px the Inbox page lists the same short rows, and opens nothing by
itself. Click a row, or focus it and press `Enter`, and what the right column would show takes the
place of the list, full width: the same head with **Priority**, **Assign to me**, **Snooze** and
the copy button, then the question's card, the document or the thread. A phone draws the list and
the opened row in its own way ([On a phone](#on-a-phone)): its strip's **←** stands for
**← Inbox**, and the rest of this section holds there too.

**← Inbox**, above the opened row, goes back to the list, at the row you opened, and so do the
browser's **Back** and `Escape`; a screen reader names it "Back to the Inbox list". The opened row
has no checkbox: `x` marks it, or its row's checkbox in the list. Answering, snoozing or
dismissing the row opens the next one, as the right column does; after the last one you are back
at the list. A row that leaves your Inbox while you read it - the agent withdraws it, or it is
answered elsewhere - takes you back to the list at its place, which says "This item left your
Inbox." until your next key or click, or until the window is 1280 px wide.

The row you opened is in the address, so a link or a reload opens it again. The first row the
right column picks by itself at 1280 px is not one you opened: when the window narrows, the list
shows.

The [Inbox drawer](#opening-the-inbox-as-a-drawer), at any width, has no right column either: each
of its rows holds its own card, a question with its controls, a thread with its messages,
**Open**, **Mark read** and **Dismiss**.

## How the list is ordered and grouped

The Inbox opens newest first, grouped by priority: one band per priority, P0 at the top, rows
whose issue has no priority last, and everything you snoozed in a folded **Later** band at the
end.

A band draws 50 rows. Where it holds more, **Show more** under it draws the next 50.

**View**, at the right end of the bar, changes all of that:

- **Sort by**: **Newest first**, the default, or Priority, Urgency, Type, Project, or Assignee.
  Whichever you pick, rows that match on it are newest first within it.
- **Group by**: the same five fields, plus **Waiting on** and **None**. **None** is one list with
  no headings. A band is drawn only when it holds a row, and a snoozed ask is in **Later**
  whatever you group by.
- **Show**: **Inbox**, the default, or **Dismissed**, the threads you have taken out of the
  Inbox. A thread stays in the Inbox, read or not, until you dismiss it.
- **Thread order**: whether a thread's replies read **Oldest first**, the default, or **Newest
  first**. This choice is yours everywhere: it sets the order of every thread in Dispatch, not
  only the ones in the Inbox.

The sort, the grouping and the **Show** switch are part of the page's address, so a link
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

### Filter

**Filter**, beside the search box at the left of the bar, narrows the list by the same five
fields: Priority, Urgency, Type, Project and Assignee. Each opens a list you can search, and every
value in it carries how many rows it holds, counted inside what the other four fields have
already narrowed — so a value that reads 3 has three rows behind it, and picking it never empties
the list.

Type is the field that tells the kinds apart: Question, Decision, Approval, Reply and Agent
message.

Each value you pick becomes a chip, on a line of its own under the bar while any filter is on.
Remove one with its ×, or all of them with **Clear filters**, at the end of that line. The filters
are in the address as well, so a narrowed list is a link.

**Blocked on you · 2**, among the bar's own controls, counts the open asks that wait on you and
that you have not snoozed, and every credential request waiting on you, whatever the filter is
set to. Hold the pointer on it to read the count with the oldest one's age, for example
`Blocked on you: 2 items, oldest 6h`. Press it to narrow the list to the asks waiting on you; the
credential requests stay above the list. It is not shown while nothing waits on you, in the
**Dismissed** view, or while the list is narrowed to one agent's asks.
On a phone it is under **Inbox options**, and the bar's **Inbox** count says how much waits on you.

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

Every ask waits on one person: whoever it was handed to, else the assignee of its issue, else the
project's default assignee. Every project names a default assignee, so every ask reaches
somebody. The **Assignee** field inside
**Filter** picks whose asks the Inbox holds. Its button reads `Assignee · you` while it is on you, and
the list it opens offers **Unassigned** and everyone who has signed in to Dispatch. Pick as many
people as you like; the button then names the one you picked, or how many.

- The Inbox opens on your own asks every visit: the asks waiting on you. Dispatch
  remembers nothing between visits.
- **Unassigned** holds the asks Dispatch names no person for, and there are none of those while
  every project names a default assignee, so it shows an empty list.
- Clear the filter to see every open ask.

The **Assign to me** button is on an ask Dispatch names no person for, so no ask carries it while
every project names a default assignee. Choosing it makes the issue yours, so the ask is in your
own list, and your counts, from then on. An ask on a project document belongs to no issue and
never has one.

To hand an open question to somebody else, choose **Hand this question to…** in the card's menu, or press `a`, and pick the person.
Hand a question on and it leaves your list and joins theirs, wherever its issue goes after that; hand it back to the issue's assignee and it follows the issue again.
The card works the same wherever the question is drawn: the Inbox, the issue page and a document's margin.
Once the question waits on somebody else, the line under it reads, for example, `Waiting on bruno, handed on by dana 20 minutes ago`.

The filter is part of the page's address: one `?assignee=` value per person, each a login or the
word `unassigned`, so a link carries the list you are looking at. `?assignee=everyone` is the
cleared filter, and an address with no `assignee` is your own asks.

Beside the filter is a **Search asks** box. Type into it and the list keeps the asks that hold
every word you typed, wherever each word sits: in the issue key, in the issue's title, in the
question itself, or in who asked it — a person's login, and for an agent the session it wrote
from, the title that session started under and the person who runs it. An ask on a project
document, which belongs to no issue, matches the document's name too. Capitals make no
difference. The `f` key puts the focus in the box from anywhere on the page, and `Escape` there
puts it back on the selected row, or on the first row when no row is selected.

The box narrows the list the Inbox already holds, as the **Assignee** filter does: nothing is
asked of the server again, so the sections, their counts and the keys that walk the list all
follow what you typed. An ask the text hides drops out of the count of ticked asks and out of the
snooze that acts on them, and keeps its tick for when it comes back. The credential requests above
the list and the **Blocked on you** summary are not narrowed. When no ask holds every word, the
list reads **Nothing matches this text**.

The text is part of the address too, as `?q=`, so a link carries what you searched for as well as
whose asks you were looking at.

While the filter names anybody but you alone, the **Waiting on you** band reads **Waiting on a
person** instead, since those asks wait on whoever holds them.

The Inbox's **Blocked on you** control, a project's **Blocked on you** pill and the Agents page's
**Needs you** pill mean one thing wherever they appear: the open asks whose turn is a person's,
that wait on you and that you have not snoozed. The Inbox's control adds the credential requests
waiting on you, and so does the sidebar's **Inbox** number, which adds your unread threads on top
of both; a project's pill counts no credential request, because a request belongs to no project.
None of them follows the filter, so a widened filter lists more asks than the number beside the
Inbox.

The Agents page links each agent's asks too. Its **Needs you** pill opens the Inbox filtered to
that agent's asks waiting on you, under an `Asks from <agent> waiting on you` chip. Choose the
chip's **×** to remove the filter, or the **↗** beside it to open the agent's
[live view](/legion/dispatch/agents/#the-live-view).

### Later and snooze

You can put off an ask instead of answering it now. Every ask has a **Snooze** control with four
choices, at the head of the right column, or on the ask's own row where there is no second
column:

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
list, at the foot of the window, so no row moves: it reads `3 selected`,
with the same four choices and **Clear selection**. If the server refuses some of them, the bar
says how many and why, and those rows stay ticked. Press `Escape` with no row focused to drop
every tick.

## Replies and agent messages

Two kinds of row in the Inbox are threads rather than questions:

- A **Reply** row is a thread you wrote in — an ask, a comment thread, a message thread on an
  issue — that somebody else has written in since you last read it.
- An **Agent message** row is a one-off message you sent an agent session that the session has
  answered.

A thread row shows what the thread is about, who it belongs to, and when it was last written in,
with a dot while it holds something you have not read. Open the row and the thread is drawn
whole: every message, each one you have not read marked **New**, and the box to reply at the end.
A reply you write here goes exactly where one written on the thread's own page goes.

Reading a thread marks it read. The row stays where it is, drawn as read: a thread stays in your
Inbox, read or not, until you dismiss it, the way an email stays in its inbox until it is
archived. Where you would rather not read them one at a time, **Mark all read**, in the bar
between **Filter** and **View**, marks every thread the list is showing. It asks nothing first:
every row is redrawn as read and every count drops at once, and if the server refuses the press
the marks come back and the bar says `Nothing was marked read.` A filtered list marks only what
it is showing, and a thread somebody wrote in after the list was read stays unread.

**Dismiss** is what takes a thread out of the Inbox. It is on the row itself — while your pointer
is on the row, and always on the row you are reading — in the right column's head, and on the
card where there is no second column. The key `e` dismisses the row you are on, and with rows
selected the selection bar dismisses all of them at once. A question has no **Dismiss**: you
answer or snooze an ask instead.

What you dismissed is behind **View → Show → Dismissed**, newest dismissal first, where the same
control reads **Move to Inbox** and one press puts the thread back. Somebody else writing in a
thread you dismissed brings it back to the Inbox, unread, on its own; a reply you send from the
**Dismissed** view leaves the thread where it is.

The **Type** filter has a value for each kind, so **Reply** narrows the list to those threads
alone, which is also what the address `/replies` opens.

In the drawer each thread row is a card, with **Open**, which goes to the thread's own page,
**Mark read** and **Dismiss**.

## Answering an ask

An ask card holds the question and the answer. The Inbox page draws it in the right column, or
below 1280 px in place of the list, for a question anchored on a quote and a question on no
document, and in the document itself for a decision block. The drawer draws it in the ask's own
row.

![An ask card in the Inbox drawer: the question, its two options and Other, a note field, and Answer.](/legion/media/dispatch/ask-card.png)

1. Read the question. The line above it shows the kind of ask, who asked, and when, and the
   question uses the full width of the card. The copy button at the end of that line copies the
   ask's `dispatch://` reference.
   Where the turn is not yours, a line under the question says whose it is.
2. Pick an option. When the ask allows more than one, the options are checkboxes. To answer in your
   own words, pick **Other** and type your answer; Other needs text.
   `1` to `9` pick an option too.
3. Add a note if you want. You can type context beside any option.
4. Choose **Answer**, or press `Ctrl+Enter` (`⌘Enter` on a Mac). `Enter` alone starts a new line.

The ask leaves the Inbox once your answer is saved. Its question, options, and your answer stay on
the issue's Conversation tab.

If the agent edits the question while you are answering, the card loads the new wording, keeps your
text, and clears your pick. Pick again so your answer matches the question you read. If someone
answered or closed the ask before you, the card says so and offers no retry.

### The card's other actions

**Answer** is the left half of one button.
The chevron on its right half opens every other action of the card, each with its key:

- **Rewrite** (`r`) asks Dispatch to rewrite the question for you ([Rewrite](#rewrite)).

- **Ask back** (`b`) turns the answer box into a question back to the agent ([Ask back](#ask-back)).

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
A badge under who asked reads **Rewriting…** while Dispatch works, then **Rewritten** once the new wording is in place.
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
choose **Save answer**, or **Cancel** to keep the answer you had. Approvals have no Change answer:
record a new review on the document instead.

The agent that asked receives the new answer as it received the first, with the answer it
replaces. Every earlier answer stays on the ask: the card reads `Changed <time>` and **Show 1
earlier answer** lists the earlier ones, oldest first. In a document decision, the decision block
is rewritten with the new answer.

If someone changed the answer after you opened the card, Dispatch keeps theirs and shows it, so
you can decide again from the current answer.

### Answered by you

**Answered by you**, beside the Inbox heading, opens a page of every answer you gave and every
reply you wrote on an ask, newest first. Each row shows when, the issue or document, the question,
and your answer or reply. **Open** takes you to the ask: an ask on a document opens that document
with the ask selected, and any other opens its turn in the issue's Conversation. An answer that is
no longer the ask's current one reads **Changed since**. Your current answers have **Change
answer**, which opens the ask's card under the row; after you save, the new answer heads the list
and the card stays open with both answers.

### Ask back

When you cannot answer yet, choose **Ask back** in the card's menu, or press `b`.
The answer box becomes a question back and keeps what you typed, and the button reads **Ask back**.
Type what you need to know and choose **Ask back**, or press `Ctrl+Enter`.
Your question is posted as a reply on the ask.
The ask stays open and waits on the agent until it replies.
`Escape` in the box turns it back into an answer.

If you type a question and choose **Answer** with no option picked, Dispatch checks first. It
offers **Ask back instead** and **Answer with it anyway**.

### Reply thread

An ask's replies read in the order you chose in **View → Thread order**: **Oldest first**, the
default, or **Newest first**. That order is the same for every thread in Dispatch — the Inbox,
the margin, a document's decision block, the Conversation tab — and the reply box sits next to
the newest message, so it is under the root in **Newest first** and at the end in **Oldest
first**.

The root and the two newest replies always show. Older ones fold behind **Show N earlier
replies**, and **Show fewer replies** folds them back; a reply you have not read never folds.
After an ask is answered, resolved, retracted, declined or withdrawn, its thread still takes a
follow-up: write it in **Reply**; in the Conversation tab and in a live document's decisions,
choose **Write a reply** first. A closed issue's document shows a decision's record only, with no
reply box, so a withdrawn ask, which only a closed issue has, takes its reply in the Conversation
tab. A reply you are still typing survives if its card remounts elsewhere, such as switching
margin tabs away and back, and if the ask is resolved while you type. If the ask opens again
before you send it, the card shows your text where the reply box was, for you to copy.

### Approvals

An agent can ask you to approve a document at a specific version.

In the right column the Inbox opens the document's latest version. The head of the column lists
each document in the request and its version. It shows **Approved** or **Awaiting approval** once it
knows the document's state. One press of **Approve** answers the whole request at the revision
shown. It approves each document at its listed version. The first document's approval chip has
its own **Request changes** button.

If a document gets a new version after the column shows the request, Dispatch refuses the answer.
The column says nothing was approved. It offers the request again with the new versions.

For other refusals from Dispatch, you see Dispatch's reason. If Dispatch refuses **Approve**
because of the form of The Spec, the reason appears only once. While the first document awaits
this request, the reason appears below its header chip. In that case, **Request changes** opens
with Dispatch's reason filled in. Otherwise, the reason appears in the column.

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
changed between the version you approved and the one you are asked to approve, with every
decision block left out of both, since the answers in those blocks are your own. A first request,
on a document nobody has approved, shows neither.

Answering the request is the same review as the **Approve** and **Request changes** buttons on the
document itself. [Documents](/legion/dispatch/documents/#approvals) covers approval states and what
a later version does to an approval.

## How an ask reaches its agents

The asking agent's name, at the end of the question's first line, opens a panel.
The panel copies the session's ID, and its title and tmux target where it has them.
It also holds **Reaches N**: every agent session that receives this ask's answer and replies, in two groups:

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

The drawer holds no second column at any width: every row is a card, as it is on the narrow
Inbox page. The actions are the same: answer, ask back, snooze, read a thread or open a row
without losing your place. The page underneath keeps its state, a half-typed message included,
so a reply you were drafting is still there when you close the drawer.

The drawer carries the same **Filter** and **View**, with choices of its own. It opens on your
own work, and what you pick there changes the drawer alone: the address of the page underneath
never moves. The **Search asks** box is the drawer's own in the same way: the drawer keeps what
you type there, and it narrows the drawer alone. The two settings that are yours rather than the
list's — the thread order and the bands you folded — are shared with the page, since they
belong to your browser.

`Escape` closes the drawer before it closes anything else behind it, and returns focus to the
button that opened it. Clicking outside the drawer closes it too. The button isn't offered on the
Inbox page itself, since the page already shows everything the drawer would.

## On a phone

On a phone the Inbox page has one bar, 44 px tall, which scrolls away with the list: **☰** for
the navigation, **Inbox** with its count, **Inbox search**, which opens the search box in the bar,
and **Inbox options**, which opens **Answered by you**, **Filter**, **Mark all read**, **Blocked on
you** and **View** in a panel over the list, so the list does not move; `Escape` or a tap outside
closes it. The chips of a narrowed list and **Clear filters** stand under the bar whether or not
the options are open. The first row starts right under the bar, and the
first band has no heading over it, so it cannot be folded there; each row still shows its priority
and its issue or document. While the Inbox loads, or if it fails to load, the Dispatch bar and its
**Menu** stay at the top.

Each row says who wrote, what it is about and what they wrote: a question names who asked on its
first line and shows the first two lines of the question under its issue or document, and a
thread shows its subject and, under its issue, who replied.

Tap a row to open it.
One strip, 44 px tall, lies over the top of the item: **←** back to the list, the item's title on one line, a settled ask record's urgency when it is blocking or high, **‹** and **›** to the previous and the next item, and **⋯** (More), which opens the item's controls over it: **Open page**, **Priority**, **Assign to me**, **Snooze**, the copy button, **Dismiss**, and **Approve** and **Request changes** for an approval.
An open question's card shows its urgency on its coloured edge alone, with no label in the strip.
The strip slides away as you scroll the item down and comes back as you scroll up, or as you move the focus into it; it stays while **⋯** is open.
The item's words start right under the strip, also while the keyboard is up.
The keys reach the controls under **⋯**: `h` and `y` open it first, and `f` opens the search box.

Under the question of an opened approval, the item shows the name and version of the one
document known to await you, or a count if several documents wait.
A request for one document shows its approval chip there; once every document in a larger
request is approved at its listed version, the item shows the lead document's chip instead.

The strip's controls always fit on the screen, down to 320 px, and no letter is drawn cut.
Where the line has no room for everything, the item's issue gives way: its title, then
its key, each ending in an ellipsis, down to the key's first three characters, as in "INF…".
A key of five characters or fewer, such as "TSK-4", stays whole at this step.
Where the line still has no room, even a short key ends in an ellipsis after fewer characters,
down to its first character, as in "W…". No part of the strip covers another part or a control.
A screen reader still reads every word in full.

The [keyboard shortcuts](/legion/dispatch/keyboard/#inbox) page lists the Inbox's keys.
