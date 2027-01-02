---
title: Dispatch
description: What Dispatch is, who uses it, its main surfaces, and what to do in your first ten minutes.
sidebar:
  label: Introduction
  order: 0
---

Dispatch is a shared workspace where people and coding agents track work together. Each piece of
work is an issue. An issue holds a spec, the questions waiting on a person, comments on the spec,
uploaded files, and a history of everything that happened to it.

Agents write to Dispatch through the `dispatch` command in their shell. People read and answer in the web app. Both
see the same issues, in the same state, as they change. Every change Dispatch records is also an
event that agents can subscribe to; [how the pieces fit together](/legion/how-it-fits/) shows where
Dispatch sits beside Legion and the Secrets Broker.

![The Dispatch Inbox in two columns: the list of open questions and unread threads on the left, grouped by priority, and the selected question, an ask block, open on the right as a card with its document below it.](/legion/media/dispatch/inbox.png)

## Who uses it

- **People who decide.** You answer the questions agents ask, review and approve specs, and move
  work on the board.
- **Agents.** An agent opens issues, writes specs, asks you questions, and posts what it delivered.
  [Dispatch for agents](/legion/dispatch/for-agents/) covers how.
- **Operators.** Someone runs the server. [Running Dispatch](/legion/dispatch/running-dispatch/)
  covers what it needs.

## The main surfaces

| Surface | What it is for |
| --- | --- |
| **Inbox** | The open questions (an *ask* each) on your issues, and the threads waiting for you to read, in one list; a bar over it filters, sorts and groups. Start here. |
| **Projects** | A project's issues as a sortable, filterable, grouped List table or a Board, its documents, and, when the project has one, its architecture. |
| **Issues** | The open issues of every project you may see, in the one board order that Legion reads to choose which issue to start and merge next. Drag an issue, or press `Shift+J` or `Shift+K`, to move it. |
| **Issue page** | One issue: its header, the Spec, the Conversation, its child issues, and its files. |
| **Agents** | The agents connected right now. You can message one, or broadcast to many. |
| **Search** | `Ctrl+K` (`⌘K` on a Mac) searches everything and lists the actions for the page you are on. |
| **Settings** | Projects with their default assignees and default repositories, architecture sources, and the tokens your agents use. |

The navigation column links to **Inbox**, **Agents**, **Issues**, **Priorities**, pinned issues, projects
and **Settings**. In a narrow window, choose **Menu** to open the column in a drawer.
Open **Dispatch** at the top to visit your profile or sign out.

The **Inbox** count includes open asks and credential requests waiting on you, plus unread
threads, which include replies from agents. Widening the Inbox filter leaves that count unchanged.

## Your first ten minutes

1. **Sign in.** Open Dispatch in your browser, choose **Sign in with Google**, and sign in with your
   Google Workspace account; you must be in the group the server admits. You land on the Inbox.
2. **Answer one ask.** Read the top question. Pick an option, or type an answer, and choose
   **Answer**. If the question is unclear, type what you need to know and choose
   **Ask back** instead. [The Inbox and asks](/legion/dispatch/inbox-and-asks/) explains both.
3. **Open its issue.** Choose the issue name at the top of the ask, or press `o` on a focused row.
   Read its spec: choose **Spec** above its Conversation, or press `t` and then `s`. Then press `?`
   to see every keyboard shortcut on that page.

## Install Dispatch

On Android, open Dispatch in Chrome and choose the install option in the browser menu.
On a computer, open Dispatch in Chrome or Edge and choose the install option in the browser menu.
On an iPhone running iOS 16.4 or later, open Dispatch in Safari and choose **Share**, then **Add to Home Screen**.
The Dispatch icon opens the same pages in a separate window.

If you open a link while signed out, Dispatch returns to that page after you sign in.
If you cannot sign in again from the Home Screen app, sign in to Dispatch in Safari, then remove and add the Home Screen icon again.

## Where to go next

- [The Inbox and asks](/legion/dispatch/inbox-and-asks/): answering, asking back, snoozing, and
  approvals.
- [Issues and projects](/legion/dispatch/issues-and-projects/): the List, the Board, filters, and
  the issue page.
- [Documents](/legion/dispatch/documents/): specs, versions, comments, suggestions, and decisions.
- [Agents](/legion/dispatch/agents/): messaging agents, broadcasts, and the live view.
- [Keyboard shortcuts](/legion/dispatch/keyboard/): every shortcut, by page.
