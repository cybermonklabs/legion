---
title: Keyboard shortcuts
description: Every keyboard shortcut in Dispatch, by page, plus the ? help and the search palette.
sidebar:
  order: 5
---

Dispatch can be driven from the keyboard. Press `?` on any page to see the shortcuts that page
offers.

`Ctrl` in a key below means `⌘` (Cmd) on a Mac, not the Control key (`⌃`), and `Alt` means `⌥`
(Option). A shortcut written `g i` is a sequence: press `g`, let go, then press `i` within a
second. While you wait, the keys pressed so far show in the bottom right corner.

While you type, single-letter page shortcuts do not interrupt your typing.
Text fields keep their own send, close, reference-picker and list keys, and a document also keeps `Ctrl+Alt+M` and `Ctrl+Alt+Y`.

## The help and the palette

![The Keyboard shortcuts help, grouped by page](/legion/media/dispatch/shortcuts.png)

`?` opens **Keyboard shortcuts**: every shortcut the current page offers, grouped by where it
applies. Type in its filter box to narrow the list. A shortcut that would do nothing right now,
such as one that needs a focused row, is greyed out.

`Ctrl+K` opens the palette. With an empty box it lists the actions for the page you are on, each
with the keys that also run it. Type to filter those actions and to search all of Dispatch. Use
the arrow keys and `Enter` to pick a row. Some actions are only in the palette, because a single
key would be too easy to press by mistake: **Close issue**, **Reopen issue**, and
**Set priority P0** to **P3**.

`/` opens the palette for search alone, with your last search selected so that typing replaces
it. `g p` opens it as a project list.

## Global

These work on every page.

| Keys | Action |
| --- | --- |
| `Ctrl+K` | Search and actions |
| `/` | Search only |
| `?` | Keyboard shortcuts |
| `c` | Create issue |
| `g i` | Go to Inbox |
| `i` | Open the Inbox as a drawer over the current page (not offered on the Inbox page itself) |
| `g a` | Go to Agents |
| `g s` | Go to Settings |
| `g d` | Go to the current project's Documents (on a project or issue page) |
| `g p` | Go to project… |
| `Shift+S` | Toggle the sidebar (wide screens) |
| `Shift+M` | Toggle the margin (wide screens, on a page with a document) |

The navigation column shows the shortcut when you focus a link. Use **Enter** on a section
heading to fold or expand it. Dispatch remembers that choice in this browser for your account.
Open **Dispatch** at the top of the column to visit your profile or sign out. **Escape**
closes the account menu and returns focus to **Dispatch**.

In a row of tabs, such as those of an issue, a project or **Priorities**, the left and right arrow
keys, `Home` and `End` move the focus. `Enter` or `Space` opens the tab that has the focus. When you
leave the row, `Tab` and `Shift+Tab` bring you back to the open tab.

## Panels

On the Inbox page, in the Inbox drawer and on the Agents page, `Shift+F` opens the **Filter**
panel. On the Inbox page and in the drawer, `Shift+V` opens the **View** menu. The focus goes to
the first control inside. If the panel is already open, the key moves the focus into it. In the
panel, `Tab` moves between the controls. `Enter` on a field opens its list: typing narrows the
list, the arrow keys move in it, and `Enter` turns a value on or off. The arrow keys move between
the choices of a group and select one. The first `Escape` closes the open list, and the next one
closes the panel. The focus then goes back to where it was before you pressed the key.

Each key works only while the page shows its control, in the bar or in **More**, and not from
inside an open panel. In the Inbox's single-item layout, both controls are in **Inbox options**,
so neither key works there.

## Inbox

From 1024 px the Inbox page is two columns, and these keys act on the **selected** row: the one
the right column is showing. Below that width they act on the **focused** row, and on the row you
opened while it stands in place of the list. In the Inbox drawer they act on the **focused** row.

| Keys | Action |
| --- | --- |
| `j` / `k` | Next / previous row |
| `↓` / `↑` | Next / previous row while the focus is in the list. In the single-item layout, a list row must have focus |
| `l` | Move focus into the reading pane. The arrow keys, Page Up, Page Down, Space, Home and End then scroll it. This shortcut needs an open item and does not run in the drawer |
| `Space` / `Shift+Space` | Scroll the open document down or up while focus stays in the list. A focused control keeps its own Space action |
| `g g` / `Shift+G` | Scroll to the start or end of the open document while focus stays in the list |
| `Enter` | Move the caret into the selected question's answer box. In the single-item layout, open the focused row first |
| `1` – `9`, `0` | Pick the corresponding option, opening the focused question first in the single-item layout. The digit after the last real option picks **Other**, with `0` for the tenth choice |
| `o` | Open the document that holds the row's question, decision or comment, at its place. A row in no document opens its ask or thread on its own page |
| `y` | Copy the selected row's reference. In the single-item layout, open the focused ask and copy from its head |
| `x` | Tick or untick the selected row, for a snooze or a dismiss of several at once |
| `Shift+X` | Tick or untick every row from the last row you ticked or unticked without the shift key to the selected row, as a shift-click on its checkbox does |
| `Shift+J` / `Shift+K` | Next / previous row, with that range carried to it; with no row to run from, they only move |
| `h` | Snooze the selected ask, or every ticked ask. In the single-item layout, open the focused ask at **Snooze** |
| `e` | Dismiss the selected thread row; in **Done**, move it back to the Inbox |
| `a` | In **Done**, press **Agree** on the selected answered ask, or take the mark off |
| `r` | Move the caret into the current thread's reply box. In **Done**, press **Change answer** on the selected answered ask |
| `f` | Move the focus to the **Search asks** box above the list |
| `Shift+F` | Open the filter panel |
| `Shift+V` | Open the display menu |
| `n` | Write a message to one or more agents (the **New message** dialog); in a text field it types the letter |
| `Escape` | Leave the search box for the selected row or the first row. Leave the reading pane for the row `l` was pressed on or the row it shows. In the single-item layout, return to the list after leaving the question or closing its menu. An active text field handles Escape first. Escape leaves the bulk snooze menu for the list. When no row is focused, it clears the selection |

If you step back to the anchor (the range's starting row) with `Shift+J` or `Shift+K`, the range
shrinks to that row. The anchor returns to the ticked or unticked state it had when you set it.
If a step cannot reach another row, no ticks change.

The digit keys and `h` act on questions. An agent-message row has no `dispatch://` reference, so `y`
does nothing on it.

## Ask card

These act on the ask card in hand: the card that holds the focus, or the card of the row the Inbox has selected.
`?` lists them first, under **Ask card**.
Inside the card's answer box only `Ctrl+Enter` and `Escape` work, so the other letters type text.
`Ctrl+Enter` sends from the answer box, an option or another control of the question, and not from the reading column itself, the card's head or a document the card shows.

| Keys | Action |
| --- | --- |
| `1` – `9`, `0` | Pick the option at that place in the list, including **Other** |
| `Enter` | Put the cursor in the answer box |
| `r` | Rewrite the question |
| `Shift+R` | Rewrite the question with your instructions: open the box above the question |
| `b` | Send what the answer box holds as a question back |
| `a` | Hand this question to… |
| `n` | Decline to answer |
| `d` | Define the words selected in the question |
| `q` | Quote the words selected in the question in your answer |
| `w` | Show or hide the original wording of a rewritten question |
| `Ctrl+Enter` | Send the answer, or the question back |
| `Escape` | Close a definition |

`r`, `Shift+R` and `n` do nothing on an approval request, which is not rewritten and cannot be declined.

## Project

| Keys | Action |
| --- | --- |
| `v` | Toggle List / Board (on the Issues tab) |

On the List table, `j` and `k` follow the current sorted, filtered page, skip collapsed groups, and scroll virtual rows into view:

| Keys | Action |
| --- | --- |
| `j` / `k` | Next / previous issue |
| `o` | Open issue |
| `Enter` | Open the focused issue (from the row) |
| `x` | Select or deselect the focused issue |

## Board

| Keys | Action |
| --- | --- |
| `j` / `k` | Next / previous card |
| `l` / `h` | Next / previous column |
| `↓` / `↑` | Next / previous card, while one is focused |
| `→` / `←` | Next / previous column, while one is focused |
| `Shift+J` / `Shift+K` | Move card down / up |
| `Shift+L` / `Shift+H` | Move card to the next / previous status |
| `o` | Open issue |
| `Enter` | Open the focused card's issue (from the card) |
| `p` | Focus the card's priority |
| `y` | Copy the card's issue reference |
| `Shift+Y` | Copy the card's issue key |
| `Escape` | Back to the card, then off it |

## Architecture

| Keys | Action |
| --- | --- |
| `j` / `k` | Next / previous component |
| `↓` / `↑` | Next / previous component, while one is focused |
| `Enter` or `o` | Open the focused component: its children, else its details |
| `l` or `→` | Into the focused component's children |
| `h` or `←` | Up one level |
| `Escape` | Back to the component row, then off it |

## Issue

| Keys | Action |
| --- | --- |
| `s` | Focus the status |
| `p` | Focus the priority |
| `0` – `3` | Set priority P0–P3 |
| `l` | Edit labels |
| `e` | Edit the title |
| `Shift+P` | Pin or unpin the issue |
| `t c` | Conversation tab |
| `t s` | Spec tab |
| `t k` | Verification tab |
| `t d` | Decisions tab |
| `t p` or `t e` | Plan tab |
| `t h` | Children tab |
| `t a` | Artifacts tab |
| `t v` | Activity tab |
| `t o` | Collaborators tab |
| `Escape` | Back out of the focused status or priority |

`0` – `3` and `Shift+P` do nothing while focus is in an ask's card or on a checkbox or option,
where the key belongs to that control.
In an ask's card, the [Ask card](#ask-card) keys are the card's own.

## Threads tab

The **Threads** tab of an issue takes the Inbox's keys for its list and its open thread.
With a thread open beside the list, they act on that thread.
Otherwise they act on the **focused** row.
In the two-column layout the tab shows its first thread when it opens, as the Inbox shows its
first item.

| Keys | Action |
| --- | --- |
| `j` / `k` | Next / previous thread. In the two-column layout, the thread opens beside the list. In the single-item layout, only the focus moves until you open a thread |
| `↓` / `↑` | Next / previous thread while the focus is in the list |
| `Enter` | Open the focused row. On an open question, move the caret into its answer box |
| `l` | Move the focus from the list into the open thread. Anywhere else on the page, `l` edits the labels |
| `Space` / `Shift+Space` | Scroll the open thread down or up while the focus stays in the list |
| `g g` / `Shift+G` | Scroll to the start or end of the open thread while the focus stays in the list |
| `r` | Move the caret into the reply box of a comment or message thread |
| `o` | Open the document that holds the thread's question, decision or comment, at its place. Also works on the thread that is already open. Does nothing, and is not offered, on a thread in no document |
| `h` | Move the focus to **Snooze** on the open question |
| `y` | Copy the thread's reference |
| `f` | Move the focus to the **Search threads** box |
| `Escape` | Leave the open thread, or the answer or reply box of any thread, for the row, or the search box for the list. The words stay in the box. In the single-item layout, return to the list, unless the caret is in a text field |

The keys of an open question, such as `n` to decline it, also work with the focus in the list.
There `1`–`9` and `0` pick an option of the question, and open the focused question first when it is not open.
On a thread without options, and with the focus outside the list and the question, `0`–`3` set the issue's priority.
The other [Issue](#issue) keys work on this tab as they do on every other tab.

## Priority and status lists

The open list of a priority control, on any page, and of the status on the default issue page. The
list opens with the current value marked. Nothing is saved before you pick a row.

| Keys | Action |
| --- | --- |
| `↓` / `↑` | Next / previous row |
| `Home` / `End` | First / last row. With `Shift`, `Ctrl`, `Alt` or `Command` they do what they do in any text box. |
| `0` – `3` | Pick P0–P3, in a priority list. Each row shows its key. A row that your search has hidden is not picked. |
| `Enter` | Pick the marked row |
| Any other character | Search the rows |
| `Escape` or `Tab` | Close the list and keep the value |

On a closed priority or status control, `↓`, `↑` and `Space` open the list, and a letter opens it
with a search for that letter. A digit on a closed priority control opens the list with that row
marked, and `Enter` picks it.

## Conversation tree

These work while the focus is in an issue's conversation tree: the Conversation tab wherever it draws the tree.
`Enter`, the digits, `a`, `e` and `r` act on the selected row.
`Tab`, `Shift+Tab`, the move keys and `Delete` act on the selected row, or on every row taken in with `Shift+↓` and `Shift+↑`; when one of those rows may not take the act, none does.
The keys written "in a row's words" or "in an option" work while you write there.
The `t` chords of the [Issue](#issue) keys and the `g` chords of the [Global](#global) keys work from a row too; any other letter that the tree does not use does nothing there.

| Keys | Action |
| --- | --- |
| `j` or `↓` | Next row |
| `k` or `↑` | Row above |
| `Home` / `End` | First row / last row |
| `←` | Fold the row, or go to the row above it |
| `→` | Unfold the row, or go to the first row under it |
| `o` | Fold the row, or unfold it |
| `Shift+←` | Fold each row under the row that has rows under it |
| `Shift+→` | Unfold the row and every row under it |
| `z` | Unfold every row you folded |
| `.` / `,` | Zoom into the row / zoom back out one level |
| `n` / `q` | Next proposal that waits for you / next open question |
| `f` | Go to the next link in the row: in its words, then in a question's options, a check's **Serves** link and the decisions under a statement; after the last, the first again. `Enter` opens the focused link |
| `Shift+↓` / `Shift+↑` | Take in the row below / the row above as well. After `Shift+↓`, `Shift+↑` gives back the last row taken in. Each row taken in has the ground of the selected row, and the focus stays on the first |
| `Enter` | Answer the open question; on a post, write a new row beside it; on any other row, write a new row under it |
| `Tab` / `Shift+Tab` | Put the row, the rows taken in, or the row being written, one level in / one level out |
| `Alt+Shift+↑` / `Alt+Shift+↓` (`⌘+Shift+↑` / `⌘+Shift+↓` on a Mac) | Move the row, or the rows taken in, up past the row above / down past the row below, among the rows under the same parent. In a row's words, the row moves with its words and the caret. At the first or the last row nothing moves, and in a row's words the key is the field's |
| `Delete` or `Backspace` | Delete the row, or every row taken in |
| `1` – `9`, `0` | Pick a numbered option of the question |
| `a` | Accept the proposal |
| `e` | Edit the proposal's words in place |
| `r` | Reject the proposal; a requirement's own checks go with it. On any other row, write a new row under it, as **Write under it** in the row's menu does; where no row may stand under it, nothing |
| `Ctrl+Z` or `u` | Undo your last accept, reject, edit, new row, move, cut, join or delete. An act on several rows is one undo |
| `Shift+F10` or the Menu key | Open the row's menu, with the focus on its first item; `Escape` closes it and gives the focus back to the row |
| `Escape` | With several rows taken in, keep only the first. Else, from a link or control in a row, go back to the row; from the row, leave the tree for the next control after it |
| `Enter` in a row's words | Cut the row in two at the caret: the row keeps the words before it, and a new row below, at the same level, takes the words after it, with the caret at its start. At the end of the words, start the next row. At the start of the words, open an empty row above. Selected words go first |
| `Backspace` at the start of a row's words | Give the words to the end of the row above, with one space between, and remove the row, with the caret at the joint. Only your own post or plain requirement joins, with no row under it and no answer beside it; else nothing happens |
| `↓` on the last line of your open question's words | Go into the question's first option |
| `Enter`, `Ctrl+Enter` or `Escape` in a proposal's words | Save the proposal's words and stop editing |
| `Tab` on a new line right after your open question, or `Enter` after `#option` at the end of its words | Make the line the question's last option |
| `Enter` in an option of your open question | Cut the option in two at the caret; at its end, open a new empty option under it |
| `Backspace` at the start of an option | Remove an empty option and go to the end of the option above. An option with words becomes a post right after the question; an option with a description stays an option |
| `↑` / `↓` in an option | The option above / below. From the first option, `↑` goes into the question's words; from the last, `↓` goes to the row below the question |
| `Escape` in an option | Close the option, save the list, and go back to the question's row |

A row's menu, under its bullet, offers **Move up**, **Move down**, **Indent** and **Outdent**, also on a row still being written.
The author of an open question also writes its options with a press on one of them.

## Document

These work in an issue's documents and in a project's documents.

| Keys | Action |
| --- | --- |
| `Ctrl+Alt+M` | Comment on the selected text |
| `Ctrl+Alt+Y` | Define the selected words, while you edit the document |
| `d` | Define the selected words of a document you are reading |
| `.` / `,` | With a row selected, zoom into the row / zoom out one level |

`Ctrl+Alt+M` is the shortcut Google Docs uses. It does what the selection bar's **Comment** does:
it opens a comment on the text you selected and puts the cursor in it. It works while the cursor is
in the document and text is selected. With nothing selected, in a comment you are writing, or on a
document you cannot edit, it does nothing.

Press `Escape` while writing to select the current outline row.
Press `Enter` or `e` to put the caret at the end of its words.
The letter shortcuts below work while a row is selected.

| Keys | Action |
| --- | --- |
| `j` or `↓` / `k` or `↑` | Select the next or previous visible row |
| `Home` / `End` | Select the first or last visible row |
| `Shift+↓` / `Shift+↑` | Extend or shrink the selection while the first selected row stays selected |
| `←` / `→` | Fold or select the parent row / unfold or select the first child row |
| `Shift+←` | Fold each child row that has rows under it |
| `Shift+→` | Unfold the selected row and every row under it |
| `o` / `z` | Toggle the fold for this row / clear all your folds in this document |
| `f` | Focus the next link in the row |
| `Escape` | Keep the first selected row if more than one is selected. Otherwise move to the next control after the editor |
| `Tab` / `Shift+Tab` | Indent or outdent the selected rows |
| `Alt+Shift+↑` / `Alt+Shift+↓` (`⌘+Shift` on Mac) | Move the selected rows with their descendants |
| `Delete` or `Backspace` | Delete the selected rows |
| `Ctrl+Z` or `u` | Undo the previous edit in one step |

While writing, `Tab` and `Shift+Tab` change a heading's level or a list item's nesting.
On a paragraph below another paragraph, `Tab` stores both as list items and nests the second under the first.
In a table, `Tab` and `Shift+Tab` move between cells.

`Enter` splits the row at the caret.
At the start of a row with words, it inserts a blank row above and keeps the caret and the address with the original words.
From the middle or end of a list item's first paragraph, `Enter` puts the words after the caret into a new item below its children.
When you split a heading in the middle, the words after the caret go into a new heading below its section.
A split in a later paragraph of a list item adds a paragraph inside the same item.
`Backspace` at the start joins the words without adding a space.
`Ctrl+Alt+F` toggles a fold while the caret is in the document.

## Threads

| Keys | Action |
| --- | --- |
| `q` | Quote the selected words of an ask, a comment, a reply or a message in the box that answers them |

## Agents

| Keys | Action |
| --- | --- |
| `j` / `k` | Next / previous agent, or closed machine when the list is grouped by machine |
| `Enter` | Message the focused agent, or open the focused machine |
| `i` | Pick an issue for the message |
| `Shift+P` | Pin or unpin the focused agent |
| `x` | Select or deselect the focused agent |
| `Shift+F` | Open the filter panel |
| `Escape` | Close the issue picker, or go back to the agent row |

## Dialogs

| Keys | Action |
| --- | --- |
| `Escape` | Close the dialog |
| `Ctrl+K` | Close the search palette |

While a dialog is open, only its own keys work.

## Writing

These keys belong to the message boxes rather than to a page. `?` lists, under **Writing**, the
keys that send and start a new line, the `/` and `!` that the live view's message box reads, the
`@`, `#` and `[[` that open the reference picker, the two `Enter` rows for a list item, and the
list keys of the last two rows.

Two boxes send on `Enter`: the live view's message box, as at the agent's terminal, and the box at
the bottom of the new issue page, where `Enter` also saves a comment being edited.
**New issue page**, under **Preview** in Settings, turns that page on. In those two boxes,
`Shift+Enter` starts a new line. It also does what the two `Enter` rows for a list item say.
`Ctrl+Enter` sends there, as in every box but an ask's option label and its option description.

Every other box starts a new line on `Enter`. That includes each box of the default issue page,
such as the box at the foot of its Conversation tab. In every other box, `Shift+Enter` starts a
plain new line, in a list item too.

An ask's option label is one line: `Enter`, `Shift+Enter` and `Ctrl+Enter` add the next option
there. `Ctrl+Enter` in an option's description does nothing.

To open the reference picker, type `@`, `#` or `[[` at the start of a word: at the start of the
text, or after a space, a tab, a line break, an opening bracket or a quote mark. The message boxes
of an issue's Threads have no reference picker.
The `@` of an email address and the `#` of `issue#5` open nothing.

| Keys | Action |
| --- | --- |
| `Ctrl+Enter` | Send, add the next option in an ask's option label, or nothing in an option's description |
| `Enter` in every other box, including each box of the default issue page | New line, or the next option in an ask's option label |
| `Enter` in the live view's message box or the box at the bottom of the new issue page | Send, or save an edited comment |
| `Shift+Enter` in the live view's message box or the box at the bottom of the new issue page | New line |
| `/` in the live view's message box, at the start of the message or after a space or a line break | Open a list of the delivery modes the session takes, and in a Send or Aside, the commands and skills the session lists. Arrow keys choose; `Tab` or `Enter` picks; `Escape` closes the list. |
| `!` at the start of a Send or Aside in the live view's message box | Run the rest of the line as a shell command, if the session supports shell input ([Agents](/legion/dispatch/agents/#read-and-send) says how it runs). |
| `@` at the start of a word | Pick an agent, a role, a person or a Date. Choose a calendar day and an optional time to insert a date. |
| `#` at the start of a word | List issues in the reference picker. Pick one to insert a link to it. |
| `[[` at the start of a word | List issues, documents, asks, comments, messages, components, agents, roles and people in the reference picker. Pick one to insert a link to it. |
| `Alt+Down` inside a saved date in an editable document | Reopen the date picker. Hover over the date to open it with the pointer. |
| `Enter` in a list item's line, with the cursor in or after its words | End the line at the cursor and start a new item below it, holding the rest of the line, with the line's indent and quote marks, and the line's outer markers written as spaces of their width. The new item repeats the line's last marker: a number counts on by one, padded with zeros to at least its old number of digits (`007.` gives `008.`, `9.` gives `10.`), and a task gets an empty box. With the cursor in the indent or the marker, with a selection, where the number would pass nine digits, or where the new item would pass the box's length limit, `Enter` starts a plain new line. |
| `Enter` at the end of a list item that holds only its marker | End the list: the marker, its box and its indent go, so the line is left blank, or holds only its quote marks, and the cursor goes to a new line below it that starts with the same quote marks. Words typed there start a paragraph after the list. |
| `Ctrl+K` | In a new comment on an issue, open the reference picker to insert a `dispatch://` link |
| `Tab` / `Shift+Tab` in a list item | Indent or outdent one level, with descendants. An item that cannot move keeps the focus. |
| `Control+M`, then `Tab` / `Shift+Tab` | Leave the text of a document, or a list in a writing box, using the next key. On a Mac, use Control, not Command. |

The `Tab` and `Shift+Tab` list keys work in documents, priority descriptions, issue-page row editors and all writing boxes.
The two `Enter` rows for a list item are those of the message boxes, where the newline key reads only the cursor's line, as GitHub's and Slack's comment boxes do.
A new numbered sublist starts at 1.
One undo takes back one list key, and the cursor or selection goes back where it was before the key.
In a document's text, `Tab` and `Shift+Tab` never move the focus: in a table they go to the next or the previous cell, and where they can move nothing, a line names the way out.
In a document that you can only read, and outside a list in a writing box, they move the focus.
Outside a list, a new line has no marker.
Another key, or leaving the box, cancels a pending `Control+M` exit.
