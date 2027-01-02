---
title: Issues and projects
description: Projects, the List and the Board, priority, assignees, labels, filters, the issue page, and pins.
sidebar:
  order: 2
---

Work in Dispatch is a set of **issues**, grouped into **projects**. A project has a short key, such
as `CORE`, and its issues are numbered under it: `CORE-1`, `CORE-2`.

## Projects

The sidebar lists every project with its count of open asks. You create a project in
**Settings → Projects** with a key and a name, and an agent creates one with `dispatch project`.
Every project also names a default assignee, the person its unowned work lands on: a project you
create takes you, and an agent's `dispatch project --default-assignee <email>` names the person
it is for.
A key that is already taken is refused, whoever asks.

A limited member can work in a project they can see but cannot change its settings, even
through a personal agent token.

The project page has these tabs.

- **Issues** shows the project's issues as a List or a Board.
  The List has a view of the open issues and a view of the done ones.
- **Documents** holds documents that belong to the project. Pick or drop a file here to upload it.
- **Architecture** shows the project's components and how much tracked work each has. The tab
  appears when you add an architecture source in **Settings → Architecture sources**.
- **Access** shows who can see the project.

Opening a project from the sidebar takes you to Architecture when the project has a source, and to
Issues otherwise. When an ask in the project is waiting on you — its next move a person's, and
you are the person it waits on — the header shows a **Blocked on you · N** pill that links to
the Inbox.
It counts no credential request: a request belongs to no project.

A project's components can come from more than one repository. Each architecture source is one
repository and the branch whose `.dispatch/architecture/` folder describes components, and the
project's model is every source's components together. In **Settings → Architecture sources**,
**Add source** takes the project, the repository and the branch; saving a repository the project
already has changes its branch, and each source's row has its own **Refresh** and **Delete**.
Deleting a source removes its components and no other source's. A component id must not repeat
across a project's sources: an import that brings an id another source already has fails for that
source, naming the id and the repository that holds it.

The Architecture tab's header has a line for each source: its repository and branch, the commit
it shows, when it was last checked, and its own **Refresh**. When a source's import fails, its line
shows the error and the commit it is still showing; its components keep their last good version
and wear a hatched outline, as a stale source's do, and every other source is untouched. A
component's details name the repository it comes from.

## Statuses

Every issue has one of nine statuses, in this order:

Triage → Icebox → Backlog → Todo → In progress → Testing → Needs review → Retro → Done

An open issue's **Status** menu offers every status except Done. **Close issue** is the way into
Done, and a closed issue offers **Reopen**, which puts it back in Backlog.

If an issue has a merged pull request, Dispatch closes it only when every check in its Verification
document passes, including checks that run after the merge. Dispatch reads each check at the same
head as `dispatch results --issue <KEY>`. An issue with no merged pull request or no Verification
document closes as before.

A refused close leaves the issue open, including on a dry run. `409 ISSUE_CHECKS_NOT_PASSING` lists
the first ten checks that do not pass and the number of any others. If every non-passing check
is one Dispatch could not read, it returns `503 ISSUE_CHECKS_UNREADABLE` with the same list and
asks you to retry. Both refusals give the results command, which shows every check. Close the
issue when all checks pass, or edit the Verification document to remove a check that no longer
applies.

Dispatch checks every issue in a close that includes children before changing any status.
If saving pending document edits changes a check, Dispatch checks it again. Those versions
stay saved even if the recheck refuses the close. Retry `503 ISSUE_CHECKS_CHANGED`, which
means the inputs changed while Dispatch read them. If a close would also change the set of
pull requests it checks, save the links, repository, or parent separately, then close the issue.

A status-change dry run to Done accepts proposed `external_links`, `repo`, and `parent` values.
Dispatch uses them to check the basis for the close without saving them or anything it discovers.
Those fields are valid only on a status-change request to Done with `dry_run: true`.

A closed issue still takes comments and messages, from people and agents: a comment, a reply, a
reply on an ask, a comment on a quote of one of its documents, and a message to an agent all post,
and a mentioned agent is still told and can answer. Everything else waits for **Reopen**: a new
ask, an answer to an ask, a suggestion, a document edit or named version, an upload, a review or
approval request, a claim, and resolving, reopening, editing, accepting or rejecting a comment
already there. Its priority, labels and other fields wait for it too, except its place on the
Board and its components; a linked GitHub issue or pull request can be taken off it, not added.

Dispatch records Legion's workflow and verifies its close.

In a project where Dispatch keeps the parent-status rule, a closed issue has no open issue below
it, at any depth and in any project. The deployment lists those projects
(`DISPATCH_PARENT_STATUS_RULE_PROJECTS`). Under the rule:

- Dispatch refuses to close an issue while an issue below it is open, including in Backlog.
- Dispatch refuses to put an open issue under a closed parent if the parent or a closed ancestor
  belongs to a listed project. Reopen the parent first, choose an open parent, or leave the issue
  without a parent.
- A person or the child's project controller can request new work by reopening a closed child in or below a listed project.
  The controller's broker credential must prove its registered session; it does not need `controller_p0` for this write.
  Reopening it also moves each closed ancestor in a listed project to In progress.

A parent can stay in Triage, Icebox or Backlog while its children are in work.

Legion admits a child only when the child carries the `legion` label itself: the label of its parent or another ancestor does not carry to it, so a child in Todo without the label waits.
In a listed project, the managing architect can use the broker credential for its current session to move an unstarted, unpaused child from Triage to Todo.
Only a person or the project's proven controller can move a Legion root to Backlog there.
The controller does not need permission to set priority P0 for that move.
The daemon still records the work and its completion, but cannot start or resume a child in Triage, Icebox or Backlog in a listed project.

In a listed project or a project with proven sessions enabled, the managing architect can move its child in In progress, Testing, Needs review or Retro to Backlog.
A child still waiting in Todo holds no admission, so its managing architect cannot park it; a person or the project's proven controller moves that child.
The same proven session can move the child back to Todo when its parent is unchanged and the child can run.
Repeating the request does not launch the child again.
A person or the project's proven controller can stop the child while it is already in Backlog.
Only a person or the controller can resume a child after that stop or when Dispatch cannot verify the managing architect's earlier park.

Removing the `legion` label needs a person or the project's proven controller.
With proven sessions enabled, that authority also applies to moving Legion work to Triage, Icebox, Backlog or Done, or changing its parent, including through **Unlink them**.
The managing architect can still park its active child and move work under another issue of its own tree.
A person or the current managing parent's proven architect can request cancellation with a recorded reason when close verification finds unfinished work and no direct child is open.
To see why a Todo child has not started, read `start_wait` in `GET /api/v2/issues/{key}?include=legion`.
When the daemon reports a hold, `start_hold_reason` gives its reason, such as `design_gate` for a hold on approval.

Before the page closes an issue with an open child, it asks Dispatch what the close would do,
even in a project that does not enforce the rule. If the close needs no confirmation, the page
saves it even if you leave before Dispatch answers. When an open issue blocks the close, the
dialog distinguishes direct children from open issues below a closed child. It offers:

- **Move them with it**: each open issue below it closes too.
- **Unlink them**: each open child stops being a child of this issue and keeps its status. The
  page offers it only when each issue that stops the close is a child.
- **Keep as it is** or **Cancel**: nothing changes. Escape does the same, and so does leaving the
  page while the dialog is open: a question nobody answers changes nothing.

Each choice lists the changes it makes before you choose it. Dispatch leaves a comment on each
other issue a choice changes. When a choice changed at least one other issue, the issue you moved
gets one more comment that lists those changes.

## The List and the Board

The **List** and **Board** buttons switch between two views of the same issues. Press `v` to
toggle. Dispatch remembers your choice.

The **List** opens on the open issues: a sortable table, initially ordered by **Queue**, with Done excluded.
Queue numbers are the waiting order of Todo issues labelled `legion`, using the Board's rank order.
Click a column heading to sort; hold Shift to add another sort column.
Use **Group by** for status, priority, assignee, created by, claimed by, or an age band.

The table scrolls vertically and horizontally inside its own box.
Its header stays visible. On phones Select, Key and Title stay pinned within 85% of the box, so a title reads as words; Priority and the other columns scroll sideways.
Title narrows and keeps its two-line clamp, even with saved desktop widths.
The box has room for at least three full issue rows; on compact windows, scroll the page to reach the table and its pager.
Drag a header edge to resize a column, double-click it to reset its width, or drag a header to reorder columns.
**Columns** hides or shows optional columns; widths, order and visibility are remembered per project.
Choose 25, 50, 100, 250 or All rows per page.
A page starting inside a group repeats that group's heading.

The horizontally scrollable status strip above the table shows full lifecycle labels and counts; every segment is a touch-sized button. Click a segment to filter to that status.
It counts what is loaded, so with closed issues unloaded it shows no Done segment at all.
Open issues load first; Done loads when the Status filter includes it or is cleared.
The open rows and filters stay usable while Done loads, or if that read fails; **Retry** asks again.
Until Done has loaded, its filter option says so instead of claiming there are no closed issues.
**Clear filters** also clears Needs you and Unread.
Tick rows to open a floating action bar with **Start next** and **Clear selection**.
Press `x` to select or deselect the row your keys are on; the search bar then acts on what you have selected, and leaving the table clears it.
An issue the table stops listing drops out of the selection, so a row listed again comes back unselected.
On phones the bar stays in one horizontally scrollable row above the project content, so it cannot cover the table or pager.
**Select all N matching** includes rows beyond the current page.
Start next moves queued selections ahead of the rest of Legion's waiting line, keeping their queue order.
Each rank change waits for the previous one. A refusal stops the later changes, and the notice identifies every issue that did not move up.
Selecting every queued row says they already start next rather than doing nothing.
A refused change stays in the shell's pending-writes indicator and has its own **Retry**.
When Start next stops before its end, by a refusal or a reload, the table names its issues and offers **Finish**, which sends the changes that are left, and **Dismiss**.

Changes made in another tab or by another person appear live without reloading.
Selection and the row being read stay in place when a live update inserts rows above it.
The Board keeps the board order within each status; sorting the table does not reorder the Board.

The board order is one order across every project: rank, then creation time, then key.
Each project's Board shows its own issues in that order.
A move can place an issue between issues of any project you may see, with
`dispatch issue-update --issue <KEY> --after <KEY> --before <KEY>` or the API's `rank: {after, before}`.
`GET /api/v1/issues?order=rank` and `GET /api/v2/issues?sort=rank` list every project's issues in that order.

![The Board, with a column per status and cards showing priority, labels, and open asks](/legion/media/dispatch/board.png)

### Open and Done

Two tabs stand above the List: **Open** and **Done**, each with its count of issues.
The count of the view on screen follows its filters.
The address of Done is `/projects/<KEY>/issues?view=done`, and a link to `/projects/<KEY>/finished` opens it too.
Done is always a table.
Pick **Board**, or press `v`, to leave it for the Board.

Done lists the project's done issues, the one closed last first.
It shows what Legion recorded for each issue:

- **Plan**: whose plan it is, its number of tasks, and the number of runs when there were several.
  Press it to read each plan with its source, run and version, and each task with its steps.
- **Duration**: the time from the first start to the last end, or `n/a` when Dispatch does not know both.
- **Attempts**, **Failures** and **Fixes**: how many of each the issue had.
- **Rating**: each rating out of 5 with its reason.
  Press it to read the whole.

Those columns do not sort or filter the table.
The others do, as in the open view.
The filter on **Closed** keeps the issues closed in the last 1, 7, 28 or 90 days, or between two days in UTC.
The open view has the **Closed** column too, hidden until you show it in **Columns**.

Done has no status strip, no checkboxes and no bulk actions, and shows at most 250 rows per page.
It keeps its own column widths, order and visibility.
While a new version of Dispatch goes out, Done can list the issues before it can show what Legion recorded for them.

### Moving cards

The Board has a column per status. Drag a card to reorder it or to change its status:

- With a mouse, press and move the card.
- On a touch screen, hold the card briefly, then drag. A quick tap opens the issue, and a swipe
  scrolls.
- With the keyboard, focus a card and press `Shift+J` or `Shift+K` to move it down or up, and
  `Shift+L` or `Shift+H` to move it to the next or previous status.

Dropping a card in Done closes the issue. Moving it out of Done reopens it.

Icebox and Done start folded, with their issue counts visible. They still take drops.
**Show Icebox and Done** opens their cards, and Dispatch remembers that choice.

The Board loads the first 50 cards of every open column at once, whether or not the column is in
view. Scroll to the end of a column or use **Load more** to see its next cards. When priority
lanes are shown, each cell loads its own cards. A folded column loads only its count.

A card with an open child stays in place while Dispatch checks a drop into Done. When an open
issue blocks the close, the Board asks the same question as the issue page (see
[Statuses](#statuses)). If Dispatch refuses a drop because of an open issue the Board could not
see below a closed child, the Board puts the card back before it asks. Other drops made while the
check is pending appear at once, but Dispatch saves them only after the checked move ends.

If someone else moved cards while you were dragging, the move fails with "The board changed while
you were moving this card - refreshed, try again." The Board shows the fresh order.

### Lanes

**Show lanes**, beside **Show Icebox and Done**, splits the Board into horizontal bands, one per
priority: P0 down to P3, then a band for issues with no priority. Cards keep their rank order
within each band. The choice persists per signed-in user, not in the page address, so it survives
a reload.

Dragging a card across lanes sets its priority, in the same drop that a drag across columns sets
its status. Keyboard roving (`j`/`k`, the arrow keys) stays within the focused lane.

A card sits in the lane of the priority its issue works at: its own, or the one it inherits (see
[Priority](#priority)). A drag within that lane keeps an inherited priority. A drag to another
lane sets the issue's own priority. A card that inherits its priority does not move to
**No priority**, because it has no priority of its own to clear.

### Priority

Priority runs from P0, the highest, to P3. An issue with no priority shows a muted **Priority**
tag. The badge is a picker wherever it appears: the issue header, a Board card, a List row, and an
Inbox card's head band. Choose it and pick a value. Closed issues cannot change priority.

The list opens on the issue's own priority, and each row shows its key: `0` to `3` pick P0 to P3 at
once. [Priority and status lists](/legion/dispatch/keyboard/#priority-and-status-lists) has the
other keys.

An issue with no priority of its own takes the priority of the nearest issue above it that has
one, in any project. Its badge shows that priority and the issue it comes from, such as
**P0 · from ACME-1**, and the key is a link to that issue. The picker sets the issue's own
priority, so for an inherited priority it reads **Unset**. A pick of **Unset** clears the issue's
own priority, and the issue then takes the priority of the nearest issue above it that has one.

These use the priority an issue works at, its own or the inherited one:

- the Board's lanes
- the List's **Priority** column, its sort and its filter
- the Inbox's grouping and its priority tag
- the `dispatch` command, which prints an inherited priority as `P0 (from ACME-1)`

Dispatch requires the `p0` scope for a write that makes an issue P0 unless a role exception applies.
A browser sign-in holds `p0`.
A personal token holds it only when its maker gave it.

These writes can make work P0:

- Set an issue's own priority to 0.
- Move an issue under a P0 parent so it inherits P0.
- Clear an issue's own priority so it inherits P0.
- Create a child with no priority of its own under a P0 parent.

The controller can make all four writes in its own project with a broker credential that proves its registered session.
The daemon grants that exception only when `legion.yaml` sets `controller_p0: true`.
A shared token does not prove the session.
The parent's architect can also create a child with no priority of its own under a P0 parent under the existing architect rule.
If no exception applies and the credential lacks `p0`, Dispatch returns `403 OAUTH_SCOPE_REQUIRED` and makes no change.

A move or a clear that makes no issue P0 needs no scope. A move to no parent never needs `p0`.

### Assignee

An ask waits on its explicitly named recipient, if it has one. Otherwise it waits on the issue's
assignee, or on the project's default assignee while nobody holds the issue. Every project names a
default, so every ask reaches somebody.
Change the issue's assignee from its header. A full member can pick **Unassigned** or someone
who has signed in. For a limited member, the API accepts themselves, the project owner, or
someone who wrote, acted, or was named on an item the member can read in that project.
The web picker does not list people for limited members. An invitation alone does not make
someone assignable.
An issue created without an assignee takes the person its token acts for, else its
parent's assignee in the same project, else its project's default. An API create with
`unassigned: true` leaves the issue unassigned. A person moves a project's default in
**Settings → Projects**.

### Labels

Choose **Labels** in the issue header to edit an issue's labels. The list offers every label used
in the project, and you can create a new one from the search box. Your changes save when the list
closes.

### Filters

In the List, each column's filter button opens a searchable list of values and their matching counts.
Title instead takes a typed, case-insensitive text filter.
Values selected in one column match any of them, except Labels, which uses all-of matching: an issue must carry every picked label, compared case-insensitively in both List and Board.
Different columns narrow one another.
Each option count applies the search and every other column's filter, not its own column's picks.
The **Search issues** box matches every word across keys, titles, assignees, creators, claim holders and labels.
A word of five or more characters can be one edit away.

The Board keeps the **Filter** strip: Labels requires every selected label, and Search matches keys and titles.
The List and Board share **Needs you** (open asks) and **Unread** (unseen activity).
The List folds unclaimed work into its **Claimed by** column: its **Nobody or lapsed** value lists the issues nobody holds plus those whose claim the server would hand over. The Board keeps its **Unclaimed** chip, and both read the same `unclaimed=1` address parameter.
The Board's **Roots only** chip, held in the address as `roots=1`, shows only issues with no parent; a card you move while it is on lands between the cards shown, and the issues it hides keep their order.
The Board's active-filter chips remove individual picks.
Filters, table sort, grouping, search and page live in the address, so a reload or shared link restores them.

An issue an agent is implementing shows **Claimed by** and the agent's name, which opens its
[live view](/legion/dispatch/agents/#the-live-view). The claim holds while that agent's session is
`live`, and while it is `unresponsive` with a last registration less than 20 minutes old: an
unresponsive session has missed its registration window but is still working, and its issue stays
claimed. The chip then reads **unresponsive since** the moment the session was last seen, and
names the moment the issue becomes takeable, 20 minutes after that one. Another agent's take is
refused until then, naming the same moment; you can take it yourself at any time. From that
moment the chip reads **takeable now** in the tone of a free issue, and the List's **Nobody or
lapsed** value (the Board's **Unclaimed** chip) lists the issue, while the session is still drawn
as unresponsive, because it has not ended and
may yet answer. A session that reads `gone` is unclaimed at once: its
[running mark](/legion/dispatch/agents/#how-dispatch-shows-an-agent) is a hollow ring and the chip
reads **not running**. Of an agent in a private project that you may not see, Dispatch says
only whether the claim can be taken now.

## Creating an issue

Press `c` anywhere. Pick the project, type a title of up to 1,000 characters, and optionally the
first line of the spec. A short moment after you stop typing the title, Dispatch lists the items
it already holds on the same subject — issues, asks, comments, messages and documents — each a
link that opens in a new tab, so your draft stays as you left it. When it searched and found
nothing it says so, and when it could not search at all it says that instead, with the words to
search for yourself. If the title closely matches an existing issue in the project, Dispatch
shows that issue and offers **Create anyway**. A new issue opens as soon as it is created.

## The issue page

![An issue page: the header, the Spec tab with the document, and the margin](/legion/media/dispatch/issue-spec.png)

### The header

The header holds the issue's key, title, and pin, then its controls in groups. When the header is
too narrow, a whole group moves to the next line:

- **State**: status, priority, assignee, progress, and an approval chip once someone has asked for
  the spec to be approved (or the steps of the project's approval gate).
- **Attention**: whose turn it is (`Waiting on you (N)` or `Waiting on agents (N)`, counting the
  issue's open asks), a warning when nobody holds the issue's message route, or its holder has
  stopped answering, and the claim with **Release** beside it.
- **Labels**, at most ten and then **+N**, which shows the rest.
- **Close issue** and **Details**. A closed issue says so above its key, with **Reopen**.

Choose the title, or press `e`, to edit it. A title shows in full, wrapped at any width, rather
than cut off after two lines. A list that still clamps a title shows the whole of it on hover.

On the new issue page (**New issue page**, under **Preview** in Settings), the header's first line
holds the path to the issue (its project, its parent with the parent's title, and its key),
**Pin**, **Close issue**, **Details**, and **⋯**, which holds **Set parent**, **Agents following**
and **Copy reference**. The whole title follows. The next line holds the status as its icon, the
priority, the pull request with its number and state, and `Waiting on you · N`, which opens the
Dashboard's list of what waits for you. On a phone the status, the priority and that count stand
above the title. When you scroll past the title, the first line shows the key and the title in
place of the path. From 1280 px, **Details** stands beside the body. Below 1280 px it lies over
the page and is shut at first, and from 768 px it opens below the first line, so its controls stay
in reach. On a phone it is a sheet. Drag its edge to change its width; a double press on the edge
puts back 384 px.

**Agents following**, under **⋯**, lists the agent sessions subscribed to the issue. **Unsubscribe**
asks one agent's program to end its subscription, after you confirm, and the program tells the
agent. The agent moves to the front of the list and reads **Unsubscribe requested** until its
program reports that it ended the subscription, or until Envoy no longer knows the agent. You cannot
take a request back, and it also ends a subscription that the agent makes later, before its program
acts. No released agent program can confirm a request yet, so it stays even after the agent has
stopped listening. If messages from the issue still reach the agent, tell it to unsubscribe. If the
agent never comes back, you need do nothing. If Dispatch refuses a request, or cannot read the list,
after you shut the list, the list opens again to say so; while you are typing in a box, **⋯** shows
**1 failed** instead, and the line waits in the list. A project document lists its subscribers the
same way.

**Details** holds the issue's other properties in six groups, each a name and a value with the
control that changes it. Each group folds, and Dispatch keeps your folds for every issue. Details
stays open or closed as you left it, on every issue, in this browser:

- **People**: the assignee, **Claimed by** with **Release**, **Messages go to**, with a line under it
  that says what the route is for, and the collaborators.
- **Labels**: the issue's labels, each a chip, with the control that adds and removes them.
- **Where it sits**: the priorities the issue advances (a limited member sees none), its parent
  (or **None**, with the control that moves the issue under another), its children and
  **All under it** with their progress, its due date, its spec's **Checklist**, and the issues it
  is **Blocked by** and **Blocks**, each with its status. Pick a due date in the box, or clear it, and the change saves when you leave the box or
  press Enter; Escape puts back the day the issue holds. A closed issue's due date can't be changed
  until the issue is reopened.
- **Review**: the approval of the issue's spec, or the steps of the project's approval gate, each
  with its state and a link to the version that waits. **Approve** and **Request changes** stand on
  the spec, and on another document while a request for it waits on you.
- **Code**: the repository the issue's work lands in, its components, its **Pull requests**, each
  with its state and checks, its other links, and its files and documents. Each list shows ten and
  then **+N**.
- **About**: who opened the issue, and when it last changed.

Under the groups come the facts of the row you focused, its pins, and the three newest events of
the issue's history. **Show the history** shows the rest.

### Links to GitHub

Dispatch stores a link of an issue as it is typed, with one exception.
A link to a pull request or an issue of GitHub's can have another form than the address of its page, such as `https://github.com/acme/web/pull/12.diff` or `https://api.github.com/repos/acme/web/pulls/12`.
Dispatch stores such a link as the address of the page with the typed link behind a `#`, as in `https://github.com/acme/web/pull/12#https://github.com/acme/web/pull/12.diff`, and encodes a space, a `%` and a `#` of the typed link.
A link that begins with the address of the page, such as one to its `/files` or to a comment, stays as it is typed.
What asks for the address of the page alone, such as the issue that a pull request belongs to, does not take the longer form for it.
To remove such a link with `dispatch issue-update --remove-external-link`, give the stored address, which `dispatch read` shows.

### Changes Dispatch has not confirmed

Every change you make — a status, a priority, an assignee, labels, a pin, an answer to an ask, a
comment, a comment resolved, an upload — is sent under a name of its own, and Dispatch makes it
once under that name however many times the page asks. So a change tried again after a lost
answer, a timeout or an outage lands exactly once, and the page keeps asking while your connection
is down, and again at once when Dispatch is reachable again; while Dispatch keeps answering the
change with an error, or the change keeps failing on its way while the rest of Dispatch answers,
the tries spread out, up to 30 seconds apart; when Dispatch answers that it is too busy and says
how long to leave it, the page waits exactly that, for a change and for what the page reads alike.
A change Dispatch is slow to finish is waited for and made once. A try that gets no answer and
shows no progress for 15 seconds is given up and made again under the same name. For an upload,
progress is the browser sending more of the file, or Dispatch saying it has received more of it:
the browser counts a piece as sent once your computer holds it ready to go, megabytes ahead of a
slow link, so Dispatch's count is what keeps a slow upload going. While an upload shows no other
progress, the page asks Dispatch for that count every 3.75 seconds, and each time the count has
grown, the 15 seconds start again from the moment the page asked the time before. So an upload is
not given up while Dispatch receives more of it at least every 7.5 seconds, and one that stops
reaching Dispatch while the browser still has more of the file to send is given up within 15 seconds
of the last of it Dispatch received. Once the browser has handed over the whole file, Dispatch has
at least 15 seconds from the first question it answers after that. Over HTTP/2 the page's question
waits behind the file, so until that first answer the page waits twice the time that the last part
needs, for at most its last 1 MiB. It takes the speed from the file itself, or 64 KiB a second for a
file under 2 MiB. That wait is at least 15 seconds and at most 4 minutes. After a try that was given
up there, the next try under the same name has a wait at least twice as long as the one before, up to
the 4 minutes. Each Dispatch process keeps that count for the uploads it receives itself, so where
more than one Dispatch process serves the page, a slow upload can still be given up and tried again
while it is going up. An upload through the `dispatch` command is kept going by Dispatch's count the
same way, on a bound of 20 seconds, and must still finish within the command's 60-second limit on
every call.

A corner of the screen accounts for the ones still out: **Saving 2 changes…**, and once one has
gone 30 seconds unconfirmed, **Dispatch has not confirmed 2 changes — still trying**, with **Stop
trying** beside each. An upload still going up reads **Uploading… 40%** instead, and never still
trying unless a try has failed. A change waiting behind an earlier one that has not gone out yet
reads **Waiting to send**, with **Discard**. A change Dispatch refuses shows its reason where you
made it, with **Retry**, when that place is a form or a field you are in front of: a comment, an
answer, the title, the priority, the assignee, the repository, the components, a new issue. A
quick control such as **Status**, **Labels** or a pin shows your choice while it is out, puts
itself back as it was if it is refused, and the corner lists the change as **Not saved: …** with
why, **Retry** and **Discard**. Changes to one issue go out in the order you made them, a card
moved on the board among them. While any change is unconfirmed the browser asks you to confirm
before you leave or reload the page, and a change a reload interrupted, an upload's file included,
is picked up again when the page comes back, in the order you made them, for the person who made
it and for nobody else: a change pending when someone else signs in at that browser, in this tab
or another, is dropped unsent. If your sign-in lapses, your changes wait, and go out once you sign
in again: the sign-in page lists them under **Kept until you sign in again as …**, a refused one
with **Discard**, and its sign-in link leaves the page without asking. Two kinds of change are only
in the open page, so a reload or that sign-in link drops them: one your browser could not store, such
as an upload whose file it could not save, or had not saved yet when your sign-in lapsed, and the
lookup, approval or denial of a machine login
code, because Dispatch does not write the code to the browser's storage. The sign-in page lists
these apart, under **Leaving this page drops this. Check it after you sign in as …, and do it again
if needed**. A stopped change that a later one replaced is listed there too, because Dispatch no
longer keeps it. Signing out asks you first,
listing each change it would discard, in this tab and in your other Dispatch tabs (when a tab does
not answer at once, it says it would also discard **any unsent changes in your other Dispatch
tabs**), and discards nothing until Dispatch has signed you out: meanwhile none of your changes
goes out in any tab (another tab's read **Waiting for a sign-out in another tab**), and if the
sign-out fails you stay signed in with every change, told **The sign-out did not go through.**
If that tab closes before it can say how the sign-out ended, the others ask Dispatch who is
signed in: signed out, your changes go there too, as the sign-out said they would; still signed
in, they go out again within seconds.
One interrupted more than five minutes ago is not sent on its own. If its request went out, the
corner lists it as it lists a change you stopped, **Not confirmed: … — it may have been saved.**
(or posted, delivered or made, by what the change does); if nothing of it went out, as **Not saved:
… — this page was closed before it went out.** Either comes with **Retry** and **Discard**. A
Retry of a stopped or interrupted change asks again under its first name, so it is saved at most
once if you retry within 24 hours of the first try; after that Dispatch no longer knows the name,
and the change may be made twice. The corner says so. A change whose answer was lost can also be
refused on its next try before Dispatch has looked for the first one, for example because you may no
longer see the issue. The first try may have been saved then, so the corner lists the change as
**Not confirmed**, with Dispatch's last answer or what a Retry does, and not as **Not saved**. For
some changes, such as a pin, Dispatch does not look for the first try at all, so every refusal shown
after a lost answer reads that way.

The place where you made the change says the same, and follows its line in the corner: a **Retry** or a
**Discard** there changes what the page says too. If a **Retry** of a change that a reload interrupted
is refused, both keep the reason until you choose **Discard** or a **Retry** succeeds. A new answer,
approval, hand-on or snooze takes the place of a refused one too. A refused change of an answer that
was saved before, or a refused request for changes on a document, stays, since its line alone still
has its words.

Both offer **Retry** after a refusal as long as Dispatch can take the same change later. For example,
a refusal because the issue is closed keeps it, since the issue can be reopened. They offer none where
only a different change can succeed: the question is already answered or was edited since, the time of
a snooze has passed, the text is too large, or a spec does not have the form it needs. A change that
replaces a version, such as an edit of a comment or an upload whose page you have left, can also be
refused because that version is no longer the current one. Its line in the corner then has only
**Discard**: read what is there now, then make the change again. If Dispatch could not read the
document that an upload would replace, nothing was uploaded, and **Retry** reads the document again.

A closed issue takes no upload: the Artifacts tab's **Upload** says **This issue is closed. Reopen
it to upload.** and picks no file, no key opens a file picker there, and a file dropped on it is
ignored.

Now and then Dispatch makes a change but its answer is lost on the way back. The change is made;
the page says so (for example **The issue “…” was made, but Dispatch lost its answer, so it may
take a moment to appear.**) and clears the form, so pressing again makes nothing twice. A new agent
token made that way has lost its value with the answer: the **New token** dialog closes, and opens
again on an empty label. The page looks for the live tokens of that label made since you pressed
**Create token** and offers to revoke the one it finds and mint another in its place, with the same
scopes and the same expiry; if it finds more than one, you pick which, and if it finds none, it
says so and revokes nothing. Every revoke asks you to confirm first, since agents using the token
stop working at once.

### The tabs

The tabs stand in one row. Where they do not all fit, as on a phone, the row scrolls sideways.

- **Conversation** holds the issue's whole conversation. **Spec**, **Verification**, **Decisions**
  and **Plan** each show one part of it
  ([Conversation, Spec, Verification, Plan and Decisions](#conversation-spec-verification-plan-and-decisions)).
- **Children** lists the issue's child issues, each with its status, how much of its own tree is
  done, and its latest activity.
- **Artifacts** lists the issue's documents and files, with a count. Pick a file, or drop one on the
  tab, add an optional summary, and choose **Upload**. Uploading a file with the same name adds a
  new version. **References** and **Referenced by** show their totals when closed. Open either list
  to see its first page, then choose **Show more references** for the next page.
- **Activity** is the issue's whole history, one line each, newest first: every comment, ask and
  message as it was posted, and everything else that happened to the issue — status moves,
  claims, document versions, uploads, subscriptions, changes to child issues. It has **Load
  older** at the bottom, a divider for each day, and a mark where your last read ends.
- **Collaborators** lists everyone who has worked the issue: Legion's agents by role, each role's
  newest session first and a superseded session naming the one that replaced it; then every other
  agent session, the most recently active first; then the people, with why each is a collaborator
  and when they last worked it. Every agent is one click from its conversation and shows whether
  it is running. When Legion's record of this issue's agents cannot be read, the tab says so
  instead of listing nothing. An issue nobody has worked reads **No one has worked this issue
  yet.**

Press `t` and then `c`, `s`, `k`, `d`, `p`, `h`, `a`, `v`, or `o` to switch to Conversation, Spec,
Verification, Decisions, Plan, Children, Artifacts, Activity, or Collaborators. `t e` opens Plan
too.

### Conversation, Spec, Verification, Plan and Decisions

Each of these tabs has an address of its own: `/issues/<key>/conversation`, `/issues/<key>/spec`,
`/issues/<key>/verification`, `/issues/<key>/plan` and `/issues/<key>/decisions`.

- **Conversation** is the issue's conversations, one card each: every ask with its replies and its answer,
  every comment thread with its replies, every message thread with its replies. The conversation
  with the newest reply is at the top, so a thread rises when someone answers it, and the whole
  list is there however old a conversation is. **All**, **Open** and **Closed** filter it: an ask
  is Closed once it is answered, resolved or retracted, a comment thread once it is resolved or its
  suggestion is accepted or rejected, and a message thread is never closed. The filter opens on
  **All** every visit. A conversation holding something you have not read is marked **New**, and
  **Jump to latest** counts those and takes you to the top.
- **Spec** is the issue's main document. [Documents](/legion/dispatch/documents/) covers it. Each
  requirement block of the spec shows what it lacks: a requirement no check serves reads
  `has no check`, and one no plan task serves reads `has no plan task` once the issue has a plan
  document. Under its words, each requirement block has a **Referenced by** toggle. It lists what
  points at the requirement, such as the checks and plan tasks that serve it. A spec that marks no
  requirements says so under the document. A past version of the spec shows none of these marks.
- **Verification** is the issue's Verification document and, under it, each check the document
  marks, with every result recorded against that check, newest first. Each check says whether a
  pass stands and from which roles, and names what Dispatch compared the results with: each head
  of the pull requests a before-merge check applies to, the branches for the other two kinds,
  or the reason there is nothing to compare with, which is one of five: the issue has no pull
  request and no branch; no open or merged pull request of the issue is one the check applies to,
  where the check names branches or the issue has other pull requests (a check that names a
  repository in `ci_repo` gives this reason only where the issue has a pull request in that
  repository, and one of the others where it has none); Dispatch could not read the repository; a
  read Dispatch made did not answer; or, for an after-merge check, the issue's work has not
  reached a repository's default branch through a merge. After-merge and default-branch checks
  keep the newest default-branch landing in each repository when a later merge goes to a side
  branch. They use that later work once a pull request lands it on the default branch.
  If a complete read finds no landing, an after-merge result can be current at the newest
  recorded merge or a descendant on its base or the default branch. After a verified landing,
  the original merges and their descendants on the recorded bases of the landing's proven
  sources can still read current. The exact recorded merge can also stay current when its base
  has been deleted, including after a squash. An after-merge pass still needs the issue's work
  to land on the default branch.
  Each result carries the whole commit, the reading its role recorded, where the commit stands,
  and whether the check's words moved after the result was recorded. Adding, changing or
  removing only the check's `branches` does not move its words.
  A retracted result shows as retracted with its reason, and counts as no evidence.
  A result can name the request its attempt answered (`dispatch result --request-id step/<id>` or
  `delivery/<id>`); Dispatch then numbers the attempt under that request and check
  (`attempt_id`, `<request id>/<check issue>/<check block id>/<n>`). A result recorded with
  `--no-ran` says the check did not run: its verdict is fail and it carries `ran: false`.
  `result.recorded` carries each of these where the result has it.
  If the project requires approval and Verification has an approved version, the list uses the latest approved version. Checks in a later draft count only after approval.
  The check verdict helps decide whether an issue with merged work can [close](#statuses).

  The results routes and the check-state settler compare the check's words in the same way. If
  neither the result's digest nor its version matches and Dispatch has no record of the earlier
  words, the result cannot supply a standing pass. A database error fails the results request.
  The settler keeps its published states until it can retry.

  For a check that names no branch, `no_pull_request_on_branches` means no pull request of the
  issue is on a branch the check applies to. It is a comparison reason, not a separate check
  state.

  The results route, the check-state settler and the merge bot's gate decide which `before_merge`
  checks apply to a pull request by one rule (`checkapply.ChecksForPR`):

  - A check that names branches applies to a pull request on one of them; a check that names no
    branch applies to each pull request on a branch no check of the issue names.
  - Dispatch uses the claim's record to decide whether the head comes from a fork.
    If there is no claim record, it uses the merge window's record.
    If neither supplies a fact, the stored branch stays eligible.
    A known fork has no branch for this rule, so only checks that name no branch apply to it,
    except for the unreadable `ci_repo` case below.
  - A check names its branches whatever its `when`, so a branch an `after_merge` check names is
    named for the checks that name no branch too.
  - A branch is named in a repository: a check whose `ci_repo` names a valid repository names its
    unqualified entries in that repository alone, and an `owner/repo:branch` entry of it only where
    `owner/repo` is that repository, naming nothing otherwise; a check with a blank or unreadable
    `ci_repo` names an `owner/repo:branch` entry in that repository alone and an unqualified entry
    in every repository.
  - An entry Dispatch cannot read as a branch names nothing, so a check whose every entry is
    unreadable applies to no pull request, unless its `ci_repo` is unreadable too.
  - A check whose `ci_repo` names a valid repository applies only to that repository's pull
    requests.
  - A check whose `ci_repo` Dispatch cannot read as `owner/repo` applies to every pull request,
    whatever branches it names, and none of its results stands in the results route, the stored
    check states or the merge bot's gate, so it holds every pull request until its `ci_repo` is
    fixed.
- **Plan** is the issue's plan document, the plan review's approval, and each plan task the
  document marks, with the requirements that task serves and the tasks it needs.
  Open **Steps and runs** inside a task to see its planned steps, their current states, and one
  table row for every run. The table shows the role, agent, model, attempt, start, end, and
  result. A task with no runs says so. Open **Other task runs** to see records that do not match
  a card in the current plan. A saved Steps address opens Plan at the task it names or at the
  task of the newest run.
  The new issue page opens Plan on the issue's timeline
  ([The Plan timeline](#the-plan-timeline)).
- **Decisions** lists the issue's decisions as Dispatch stores them, in order: the open questions
  its spec asks, the agent decisions waiting for your review, each with **Keep** and **Change**,
  your own decisions, and the ones since replaced. An agent's decision is a `decision` block in a
  document of the issue, and yours is a question you answered. Each decision links the spec
  blocks it shaped.

The issue's own address, `/issues/<key>`, opens the Spec tab. Where the Conversation draws the
issue's conversation tree and neither the spec nor the Verification document holds words yet, it
opens Conversation instead. A link to a block of the spec opens the Spec tab, and so does a link to
a comment or an ask of the spec on an issue that has no **Threads** tab.

Where the Conversation draws the conversation tree, **Spec**, **Verification** and **Decisions**
list the requirements, checks and answered questions of the tree first. A written document stands
below them, and the open questions stand below the answered ones.
The link of a question, a comment or a message that stands in the tree opens the Conversation at
its row; the link of any other opens its thread in **Threads**, and so does **Open the whole
thread** on the **Dashboard**. A second at the end of the tree marks the issue read, as the newest
thread on screen in **Threads** does. A thread, a question or an issue behind an open dialog is not
marked.

An issue with no Verification document, or no plan document, shows on that tab the
`dispatch artifact` command that makes one. Once the tree holds a requirement or a check, the
Verification tab shows the tree instead: the checks are written there, under their requirements.

### The Plan timeline

The timeline shows the issue's work over time: its tasks, the issues under it, and its pull requests and documents.
An issue with no task, no child issue, and no pull request or document beyond its own spec, plan and verification has no timeline.
Its rows follow the order of the plan's steps.
A task outside the plan, or one the plan marks overtaken, has a row only if it ran or wrote something, and stands after the plan's tasks.

The timeline is on the new issue page (**New issue page** under **Preview** in Settings),
which opens **Plan** on it.
**Tasks**, beside **Timeline**, lists the plan's tasks as rows of the outline, each after the tasks it needs.
Under **Tasks**, each task also names the requirement it serves, the other statements it serves under **Also under**,
and every task it needs.
The timeline names no requirement or statement.
Press a task's row, or press `Enter` or `Space` on it, to open its details under its name, and again to close them.
A drag along the row opens nothing.
The details list every task it waits for, and each run of its steps with its agent.
**Open in the plan document** opens the task's words.
The focused row also shows its task in **Details**.
An address that names a plan task opens the timeline with that task's row focused and its details open.
If the timeline leaves that task out, or cannot be read and holds no earlier answer, the address opens the task's **Steps and runs** under the timeline instead.
An issue with no plan task says so, and shows the timeline under that message.

Above the rows, one line counts the issue's tasks, such as **3 finished, 5 started, 15 not started.**
With issues under it, it counts them too:
**Tasks: 3 finished, 5 started, 15 not started.
All issues under it: 103 finished, 13 started, 10 not started.**
The next line says when the issue is expected to finish, such as **Expected to finish about 11 Jan (5 – 28 Jan).**
If the issue's due date falls inside that range, the line adds **It may be late: due 8 Jan.**
If the due date comes before the range starts, it adds **Late: due 1 Jan.**
After it, the line says how many tasks have no estimate, and how many have no date and are not counted,
such as **1 task has no estimate, and 1 task has no date and is not counted.**
While a step other than a plan step has a result and no end time, in the issue or in an issue under it, or the timeline leaves out runs of the issues under it, the timeline does not know how long the steps ran or how many ran at once, so the finish may come sooner:
the line says **Expected to finish about 11 Jan or sooner.** with no range, and adds **It may be late: due 8 Jan.** only when that day is after the due day.
Once the due day has passed, an open issue says **Late: due 1 Jan.** in red, with or without a finish date, and also when it has no timeline.
When the timeline leaves tasks or issues under it out, the issue has no finish date, and the line says why, such as **No finish date: 12 tasks are not shown.**
Press the line to see where its hours come from and how many tasks it lets run at once.
Red means worse than planned: late, more hours than expected, or sent back.
Dates and times are written in the browser's language, as on the rest of the page; the examples here are in British English.

#### A task's row

The row shows whether the task is done, under way or not started, its name,
the day it was done or is expected by, and its hours.
**6h of 10h expected**, over a small bar, means the task's steps have run for 6 hours and 10 hours are expected.
When a step it counts has a result and no end time, the hours say **at least 6h**, or **hours not known** when no hour is known.
A finished task says **took 17h, 33h expected** instead.
A step is the work of one role: plan, implement, test, review, accept or merge.
Two steps that run at once for an hour count one hour, and plan and retrospective steps count none.
The row also says how many times a test or a review sent the work back, whether no step has run for more than a day,
and which task it waits for.
Its details also give the agent's estimate of the work and how many agents worked on it,
such as **The agent's estimate of the work: 12h. With reviews, repairs and waits, OSSV tasks take 3.3 times that.**
`j`/`k` or the arrow keys move to the next row and open its details; the row they leave closes its details.
More than five tasks in a row that have not started and have no estimate fold into one row.
A press on a fold opens it, and another press closes it.

A task is done when Legion records that it passed,
or when every step planned for it passed the last time it ran, no step of it is running,
and each of its pull requests is merged or closed, with at least one merged.
A merged pull request alone does not make a task done.

On the right, each time a step of the task ran is a bar marked with its role, as the key above the rows shows,
and a thin line shows the time when no step of the task ran.
A test or a review that sent the work back has a line under its bar.
Each pull request of the task is a line under its bars: an outline until its first approving or change-requesting review,
then a filled line while it is open, and a dot when it merges.
Dispatch knows the first review only in a repository the merge window watches.
Elsewhere, where the merge window holds no record of the pull request, or where Dispatch has seen a review but not when the first one was,
the line is filled from the start, as it is for a draft that nobody has reviewed.
A document that a step of the task wrote is a small square.
Pull requests and documents that belong to no task are in the last row, **Not tied to a task**.

#### Expected hours and days

A task's expected hours are the plan's estimate for it, multiplied by the median of how long the project's finished tasks took against their estimates.
Those are the finished tasks of the project's newest finished issues: up to 200 tasks, from up to 800 issues.
Each one counts its hours as a row does, against its estimate when its work began.
The range of the finish comes from the middle half of those tasks.
While the project has fewer than 5 finished tasks, the expected hours are the plan's estimates, a row's details give only the agent's estimate, and the finish has no range.
The same holds when Dispatch cannot read that history in time, and the finish's details then say the history could not be read, or, when the runs of the issues under it could not be read either, only that the hours are as the agents wrote them.

A task that is not done is expected to start now if a step of it is running.
Otherwise it starts when the tasks it needs are expected to end,
and when no more tasks would run at once than have run at once so far, or one at a time while none has run.
The steps of the issues under it count among the tasks that ran at once, each step as one.
It then takes what is left of its expected hours, which an outlined bar shows.
On a wide window, an arrow runs right from the end of the unfinished task it needs that is expected to end last, and turns down to that bar;
point at the row or focus it to see an arrow from each task it needs.
A task with no estimate, or in a circle of tasks that need each other, has no expected day,
and neither has any task that waits for it, directly or through other tasks; each such row says why.
No arrow runs to or from a task with no expected day.
A running task with no expected day keeps its place among the tasks at once until it ends, and so does a running step of an issue that is under it and started.
While such tasks take every place, the tasks that wait for a place have no expected day,
and the line above the rows says **No finish date** and why.
Lines through the rows mark now, the due date (dashed) and the expected finish.
Above the rows, each has its words on a line of its own that ends at its line, such as **Now**, **Due 8 Jan** and **Finish 11 Jan**;
on a closed issue, **Closed** stands for **Now**.
Between them, the dates and hours stand 1, 3, 6 or 12 hours apart, 1, 2 or 7 days apart, or a whole number of 4 weeks apart.

#### Milestones

A plan can group the issue's tasks into milestones.
Each milestone is a row on top, with its tasks a step in under it; **Tasks in no milestone** heads the rest.
Its sign says whether it is done, under way, not started or blocked, and its words give its due day and its owner's estimate,
such as **Due 8 Jan. Expected 6 Jan.**, **Expected 9 Jan, first said 6 Jan.**, or **No estimate.**
**Late: due 5 Jan.** is red once the due day has passed or when the estimate comes after it, and **Expected 1 Jan, not done.** is red once that day has passed.
A diamond marks the due day; a filled bar spans its tasks' work so far, an outline runs on to the estimate, and the part after the due day is red.
A milestone marked done is done. Otherwise the sign shows the status its owner set, if any (`dispatch milestone set --status`).
With no status, the sign follows its tasks, or, for a milestone with no tasks, its issues: it is done when all of them are closed, and under way once one of them is closed or at work.
A blocked milestone's words start with **Blocked:** and its owner's reason, in amber; red stays for late.
Open, it says who set the status and when, and what its tasks show where they say otherwise.
The first milestone that is under way is open. Press a milestone to open or close it:
it gives how many of its tasks finished, their hours, the day they point to, what it waits for, who set its estimate and due day, its issues,
and the questions it waits for, each with whether it is answered; an answered or closed question no longer holds it.
While a milestone is still to deliver and waits for an open question asked of you, its words start with **needs you**, which opens the question.
On an open issue, whoever may set the issue's due date can set or clear a milestone's due day there, under **Due day**.
An arrow runs from a milestone to one that waits for it, unless the waiting one has started or tasks wait in both directions.
With milestones, the finish is the latest estimate of those not done; where one of them has none, the line says **No finish date: 1 milestone has no estimate.**

#### Issues under it

Below the issue's own tasks stand the issues under it: its child issues, their children, and so on, up to 1,000 of them.
Each started one has a row: one in **In progress**, **Testing**, **Needs review** or **Retro**, or in a status the page does not know.
The row shows its title, which opens the issue, its status, its key, and, from two on, its number of tasks.
In **In progress**, **Testing** and **Needs review**, it also says how long the issue has stood in that status, such as **Needs review for 12 days**.
Two stretches in the same status less than an hour apart count as one.
Its row draws as a task's does: each run of its steps is a bar marked with its role,
and a thin line shows the time since it first stood in one of those three statuses when no step ran.
The issue that has stood longest in its status comes first.
After more than 4 days in one status, that time stands on a line of its own,
and the line of counts adds how many of the started ones have stood that long.
If Dispatch cannot read those times in time, the line of counts says so, and the rows have no bars or times.
If it cannot read their runs in time, the line of counts says so, and the rows have no bars and no thin line.
An issue with more runs than Dispatch reads shows its newest ones and has no thin line.
The open ones in **Triage**, **Icebox**, **Backlog** or **Todo** fold into one row, such as **10 issues not started**.
The done or closed ones fold into another, such as **103 issues finished, 19 Nov – 29 Dec**,
with a mark for each day that is as high as the number of issues that closed on it, up to 10.
Press an issue's row, or press `Enter` or `Space` on it, to see its tasks, each with its estimate and what it waits for.
Its title opens the issue.
Their tasks count neither in the line of counts nor in the finish.
The timeline reads again when an issue under it is added, removed or closed, changes its status, title or plan,
or when a run of it records its end or its result.
A task of the issue that needs a task of an issue under it has no expected day until that issue is closed as done.

#### Time shown

The **Legion's agents** strip on top shows how many of Legion's agents worked at once.
Where agents outside Legion wrote on the issue or on the issues under it, the strip reads **Agents** and counts them too, in grey.
Their writes do not show whether they still work, so when no step of Legion runs, the strip gives only the most at once.
If Dispatch could not read the runs of the issues under it, the strip says **not known**;
if it read only some of them or of the writes of agents outside Legion, or left some tasks or issues out, it says **at least**, such as **at least 3 at once**.
If the issue's work began more than 4 days ago and a step ran in the last 4 days, the timeline opens on those days;
otherwise it opens on the last 2 weeks by the same rule, or else on all of the issue's time.
**Time shown** changes how much time it shows.
When the finish or the due date falls outside that time, its day stands at the edge, and pressing it shows all of the time.
**Only what changed in the last** dims each task that did not change in the time it names, and **Show all** dims none.
On a narrow screen it reads **Changed in the last**, or **Changed** on the narrowest phones, and **Show all** reads **All**.
On a closed issue, the timeline ends where the issue closed and expects nothing more.

For an issue that Legion does not run, the rows are the plan document's tasks, none of them with steps,
and the tasks are expected one at a time, starting now.
The issue's pull requests and documents are all in **Not tied to a task**.

Each agent outside Legion that wrote on the issue or its documents has a row after the tasks and the issues under it.
Its name opens its session. Each bar is a span of its writes: writes less than 2 hours apart make one span.
Press the row, or press `Enter` or `Space` on it, to see its newest three spans, with a button for the earlier ones.
Each span gives its number of writes and the issue's documents and pull requests dated within it.
Dispatch does not record who wrote those, so they are what came out in that span, not what that agent made.
These rows count in neither the line of counts nor the finish.
The agents outside Legion that wrote on the issues under it count in the **Agents** strip, but their rows do not draw those writes.
If Dispatch left older spans out, the line of counts says how many; if it could not read the writes, it says so.

### What references the issue

**Referenced by**, at the foot of the page, lists every issue, document, ask, comment, and message
that links here. Its button reads and opens the list, and then shows how many there are. Every view
has it but **Threads** and the **Artifacts** tab, which has a list of its own.

### Writing in the Conversation

The box at the foot of the Conversation posts a comment on the issue, on a closed issue too: its
composers, **Reply** on a message and a delivery's **Retry** all work there, and you can still
comment on a quote of its documents: select the text and choose **Comment**, which with
**Define** is all the selection bar offers on a closed issue's document, and the comment opens in
the margin.
Type `@` to mention an agent role or a live agent session; the comment is then delivered to it.
The picker also offers, under **Not running**, this issue's Legion roles that no running agent holds; a
mention picked there is addressed to the role, and the comment is posted on the issue, but its
delivery fails while nobody holds that role, since there is no session to take it. The thread
shows that failed attempt with **Retry** beside it, which sends to whoever holds the role at the
time; that Retry is offered for three days, after which a fresh comment is the way to reach the
role. Start the comment with `/btw` or `/aside` followed by a space to choose how a mentioned agent
receives it.
[Agents](/legion/dispatch/agents/#sending-to-one-agent) explains the delivery modes.

A failed delivery says to whom it went, why it failed, when Dispatch first tried it, and after how long and when Dispatch gave up, in your own time zone.
If Dispatch gave up within a minute, it gives one time.
If Dispatch never tried to send it, the delivery says so, and when Dispatch gave up.
A comment's mention, a message to an agent and each recipient of a broadcast all read this way.
A delivery that Dispatch had recorded as sent or kept before it failed shows its reason alone.
A failed mention offers no **Retry** once a later attempt was sent.

Select words of a comment, a reply or a message in the Conversation and choose **Quote reply** on the bar that appears over them, or press `q`.
The words go into the box that answers them as a quote, with the cursor on the line under it.
For a message, the box at the foot of the tab then replies to that message.

In a document, select text and choose **Quote reply**.
Press `q` when reading, or `Ctrl+Alt+Q` (`⌘+Option+Q` on a Mac) when editing.
On an issue, the conversation composer gets the quote and a link back to the document.
On a live project document, a selection within one block can start an anchored comment in the margin.
A selection across blocks starts a document comment with a link to the first selected block.
In a document that you can edit or comment on, a drag from one table cell to another selects the cells, and selected cells offer no **Quote reply**.
A saved project version starts a document comment with a link to the saved block.

Paste or drop a picture into the box to show it inline, or any other file to attach it.

Press `Ctrl+Enter` (`⌘Enter` on a Mac) to send. `Enter` alone starts a new line.

To change a comment you wrote, choose **Edit** on it.
The editor reads the comment as it opens, and **Save** shows **Reading the comment…** until that read is in.
If the read fails, the editor says so with **Retry**, and your text stays in the field.
**Save** then reads the comment again rather than saving.
Dispatch saves your edit only over the version of the comment that the editor read.
If the comment changed after that read, Dispatch refuses the save and writes nothing.
The editor then says **This comment changed since you wrote your edit.**
It shows the current comment in the field, read only, with your exact edit beside it.
**Use my edit** puts your edit back in the field, and **Save** then sends it as a new save over the version now shown.
**Discard my edit** closes the editor without saving your edit.
If the editor cannot read the current comment, it says so with **Retry**, and offers **Use my edit** only once that read is in.

An edit that an earlier version of this page kept is never sent again.
The page reads the comment instead.
If the comment already holds the edit, nothing is sent.
If it does not, the editor shows the current comment with the edit beside it.
Choose **Use my edit** and then **Save** to save it, or **Discard my edit**.
If that read fails, or you stop it, the editor offers **Check again**, which only reads the comment again.

## Pins

Pins keep things you return to within reach.

- **An issue.** Choose the pin next to the title, or press `Shift+P`. Pinned issues appear under
  **Pinned** in the sidebar, with their open-ask counts.
- **A Conversation entry.** Every entry has a pin at its top right. Pinned entries appear in the
  margin's **Pinned** tab beside the document, each with **Unpin**.
- **An agent.** On the Agents page, a pinned agent stays at the top of the list.
