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

## Inbox

From 1280 px the Inbox page is two columns, and these keys act on the **selected** row: the one
the right column is showing. Below that width they act on the **focused** row, and on the row you
opened while it stands in place of the list. In the Inbox drawer they act on the **focused** row.

| Keys | Action |
| --- | --- |
| `j` / `k` | Next / previous row |
| `↓` / `↑` | Next / previous row, while the focus is in the list (below 1280 px, while a row is focused) |
| `l` | Move the focus into the reading pane, which the arrow keys, Page Up, Page Down, Space, Home and End then scroll (nothing in the drawer, or below 1280 px with no row open) |
| `Enter` | Answer the selected ask (moves into its answer box, opening the note field of an ask block first); below 1280 px, on a focused row, open it in place of the list |
| `1` – `9` | Pick option 1–9 of the selected ask; below 1280 px, on a focused row, open it and pick there |
| `o` | Open the row's issue, document or thread on its own page; below 1280 px a focused thread row's `o` goes to the thread's page too, where a tap on its title opens the row in place |
| `y` | Copy the selected row's reference; below 1280 px, on a focused ask row, open it and copy from its head |
| `x` | Tick or untick the selected row, for a snooze or a dismiss of several at once |
| `Shift+X` | Tick or untick every row from the last row you ticked or unticked without the shift key to the selected row, as a shift-click on its checkbox does |
| `Shift+J` / `Shift+K` | Next / previous row, with that range carried to it; with no row to run from, they only move |
| `h` | Snooze the selected ask, or every ticked ask; below 1280 px, on a focused row, open it at its **Snooze** |
| `e` | Dismiss the selected thread row; in **Done**, move it back to the Inbox |
| `a` | In **Done**, press **Agree** on the selected answered ask, or take the mark off |
| `r` | In **Done**, press **Change answer** on the selected answered ask, which opens its card in the change form |
| `f` | Move the focus to the **Search asks** box above the list |
| `n` | Write a message to one or more agents (the **New message** dialog); in a text field it types the letter |
| `Escape` | From the search box, to the selected row, or the first row where none is selected; from the right column, back to the row `l` was pressed on, else the row it is showing; then back to the row, then off it; below 1280 px, from an open row - its **Snooze** and **Priority** included - back to the list (from inside its question, first out of the question; in a text field, Escape is the field's); from the bulk snooze menu, back to the list; with no row focused, drop every tick |

If you step back to the anchor (the range's starting row) with `Shift+J` or `Shift+K`, the range
shrinks to that row. The anchor returns to the ticked or unticked state it had when you set it.
If a step cannot reach another row, no ticks change.

`Enter`, `1` – `9` and `h` are an open question's: a thread row has no options, no answer box and
no snooze, so they do nothing on one. An agent-message row has no `dispatch://` reference, so `y`
does nothing on one either.

## Ask card

These act on the ask card in hand: the card that holds the focus, or the card of the row the Inbox has selected.
`?` lists them first, under **Ask card**.
Inside the card's answer box only `Ctrl+Enter` and `Escape` work, so the other letters type text.

| Keys | Action |
| --- | --- |
| `1` – `9` | Pick option 1–9 |
| `Enter` | Put the cursor in the answer box |
| `r` | Rewrite the question |
| `b` | Send what the answer box holds as a question back |
| `a` | Hand this question to… |
| `n` | Decline to answer |
| `d` | Define the words selected in the question |
| `q` | Quote the words selected in the question in your answer |
| `w` | Show or hide the original wording of a rewritten question |
| `Ctrl+Enter` | Send the answer, or the question back |
| `Escape` | Close a definition |

`r` and `n` do nothing on an approval request, which is not rewritten and cannot be declined.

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
| `t s` | Spec tab |
| `t k` | Verification tab |
| `t p` | Plan tab |
| `t e` | Steps tab |
| `t c` | Conversation tab |
| `t h` | Children tab |
| `t a` | Artifacts tab |
| `t v` | Activity tab |
| `t d` | Decisions tab |
| `t o` | Collaborators tab |
| `Escape` | Back out of the focused status or priority |

`0` – `3` and `Shift+P` do nothing while focus is in an ask's card or on a checkbox or option,
where the key belongs to that control.
In an ask's card, the [Ask card](#ask-card) keys are the card's own.

## Document

These work in an issue's documents and in a project's documents.

| Keys | Action |
| --- | --- |
| `Ctrl+Alt+M` | Comment on the selected text |
| `Ctrl+Alt+Y` | Define the selected words, while you edit the document |
| `d` | Define the selected words of a document you are reading |

`Ctrl+Alt+M` is the shortcut Google Docs uses. It does what the selection bar's **Comment** does:
it opens a comment on the text you selected and puts the cursor in it. It works while the cursor is
in the document and text is selected. With nothing selected, in a comment you are writing, or on a
document you cannot edit, it does nothing.

## Threads

| Keys | Action |
| --- | --- |
| `q` | Quote the selected words of an ask, a comment, a reply or a message in the box that answers them |

## Agents

| Keys | Action |
| --- | --- |
| `j` / `k` | Next / previous agent |
| `Enter` | Message the focused agent |
| `i` | Pick an issue for the message |
| `Shift+P` | Pin or unpin the focused agent |
| `x` | Select or deselect the focused agent |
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
`@`, `#` and `[[` that open the reference picker, and the list keys of the last two rows.

Two boxes send on `Enter`: the live view's message box, as at the agent's terminal, and the box at
the bottom of the new issue page, where `Enter` also saves a comment being edited.
**New issue page**, under **Preview** in Settings, turns that page on. In those two boxes,
`Shift+Enter` starts a new line. It also does what the two `Enter` rows for a list item say.
`Ctrl+Enter` sends there, as in every box but an ask's option label.

Every other box starts a new line on `Enter`. That includes each box of the default issue page,
such as the box at the foot of its Conversation tab. In every other box, `Shift+Enter` starts a
plain new line, in a list item too.

An ask's option label is one line: `Enter` and `Ctrl+Enter` add the next option there.

To open the reference picker, type `@`, `#` or `[[` at the start of a word: at the start of the
text, or after a space, a tab, a line break, an opening bracket or a quote mark.
The `@` of an email address and the `#` of `issue#5` open nothing.

| Keys | Action |
| --- | --- |
| `Ctrl+Enter` | Send, or add the next option in an ask's option label |
| `Enter` in every other box, including each box of the default issue page | New line, or the next option in an ask's option label |
| `Enter` in the live view's message box or the box at the bottom of the new issue page | Send, or save an edited comment |
| `Shift+Enter` in the live view's message box or the box at the bottom of the new issue page | New line |
| `/` in the live view's message box, at the start of the message or after a space or a line break | Open a list of the delivery modes the session takes, and in a Send or Aside, the commands and skills the session lists. Arrow keys choose; `Tab` or `Enter` picks; `Escape` closes the list. |
| `!` at the start of a Send or Aside in the live view's message box | Run the rest of the line as a shell command, if the session supports shell input ([Agents](/legion/dispatch/agents/#read-and-send) says how it runs). |
| `@` at the start of a word | List agents, roles and people in the reference picker. Pick one to insert a link to it. |
| `#` at the start of a word | List issues in the reference picker. Pick one to insert a link to it. |
| `[[` at the start of a word | List issues, documents, asks, comments, messages, components, agents, roles and people in the reference picker. Pick one to insert a link to it. |
| `Enter` in a list item's line | Start the next item of the list, with the same indent and marker, holding the rest of the line. A number counts on, up to 999999999, and a task item gets an empty box. At the start of the item's words, or before them, the new item holds all the words, a task's box with them, and the item above is left empty; where that leaves a line of three or more `-` or `*` markers, which Markdown reads as a rule, the innermost list takes the other of `-` and `*`. In bold, italic, struck-through or linked words, each part keeps that formatting, and the spaces right after the cursor start the new item's words, outside it, with the cursor before them. Inside a picture, an HTML tag, an autolink, a bare web address, a reference link written `[words][]` or `[words]`, a character reference such as `&amp;`, an escape, or a code span whose code the split would change, `Enter` splits at the nearer edge of it, before it when both edges are as near. Where the new item's words start with bold, italic, strikethrough, a link written `[words](address)` or a reference link written `[words][label]`, the cursor goes inside that formatting, but not inside inline code. On a line of two markers, such as `- - Bravo`, a cursor past the start of the second marker is in the inner item, and `Enter` acts on that item. At the end of an item's words, where a blank line and then a sublist whose first item is empty or numbered other than 1 follow, the new item holds that sublist: the sublist's first marker goes on the new item's line, as in `- - `, with the cursor before it; after a task, the new item's line, with its empty box, goes before the blank line instead. |
| `Enter` on an empty list item | On the last item of a sublist, move the item out one level, as `Shift+Tab` does; an empty task stays a task, with an unchecked box. Where the parent item has a paragraph or other blocks after that sublist, a document puts them in an item of their own right after the moved item, and a writing box changes nothing, since it would have to write a marker on a later line. On an empty item that holds a sublist, such as the outer item of `- - `, put a new empty item right before it, which keeps its sublist; a writing box changes nothing where each way of writing that new item would change a block after the sublist or read the item otherwise. On another item of a sublist, remove its marker: the line becomes a line of the parent item, with a blank line before and after it, or, where the marker follows the parent's on the line, the parent's own line. At the first level, end the list: the marker goes, and a blank line separates the line from the list items before and after it, so what you type there is a paragraph of its own. Where the change would put a later block in another item, or read it as another kind of block or with other words, a writing box changes nothing. |
| `Ctrl+K` | In a new comment on an issue, open the reference picker to insert a `dispatch://` link |
| `Tab` / `Shift+Tab` in a list item | Indent or outdent one level, with descendants. An item that cannot move keeps the focus. On a line of two markers, such as `- - Bravo`, a cursor past the start of the second marker moves the inner item. In a writing box a cursor before an item's words, such as at the line's start or in the marker, goes to the start of those words, past the opening `**` or other formatting they start with, when the item moves. Any other cursor stays where it was, moved only with the text the key changes. When nothing moves, the cursor stays where it was. A writing box changes nothing if the result would change another block's place, kind or words, or fail to keep the moved items at their new place. |
| `Control+M`, then `Tab` / `Shift+Tab` | Leave a list using the next key. On a Mac, use Control, not Command. |

The `Tab` and `Shift+Tab` list keys work in documents, priority descriptions, issue-page row editors and all writing boxes.
The two `Enter` rows for a list item are those of the message boxes.
The newline key also splits a later paragraph held directly by the item, keeping earlier paragraphs in that item and moving everything after the split into the new one.
A paragraph inside a quote or child item belongs to that container instead.
When changing a bullet to avoid a thematic break would join an adjacent list, nested markers move to lines of their own instead, keeping the lists separate and the cursor before the original words.
A new numbered sublist starts at 1.
One undo takes back one list key, and the cursor or selection goes back where it was before the key.
In a writing box, words typed, pasted, dropped or written with an input method right before the second marker of a line of two markers, such as after the first `- ` of `- - Bravo`, go on the first item's own line, and the second marker moves to a line of its own under them, as in a document.
Spaces at the start of words put in there, or typed alone there, add nothing, as in a document, and empty lines before pasted or dropped words are left out, as a document leaves them out.
Where the box's length limit leaves no room for the second marker's own line, the words do not go in.
Outside a list, `Tab` and `Shift+Tab` move focus as before, and a new line has no marker.
Another key, or leaving the box, cancels a pending `Control+M` exit.
