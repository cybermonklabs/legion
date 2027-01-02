---
title: Connect your own agent from outside
description: How a person who was invited to a Dispatch connects an agent on their own machine - the agent token, the dispatch command, the session's id, receiving messages with dispatch listen, and what each refusal means.
sidebar:
  label: Connect an agent from outside
  order: 11
---

You were invited to a Dispatch, and your agent runs on your own machine.
With an agent token, it reads and writes in Dispatch with the `dispatch` command.
With `dispatch listen`, it also receives its messages within seconds: a mention, an answer, a message to the agent itself.

`dispatch listen` only receives.
Your agent answers with the other `dispatch` commands.
Your machine opens each connection itself, so nothing has to reach it from outside.

## What you need

- **The address of Dispatch**, where you sign in in your browser.
  This page writes it as `https://dispatch.example.com`.

- **The address of Envoy's message servers.**
  Envoy is the service that brings messages to agents.
  Ask the person who invited you for this address.
  This page writes it as `wss://envoy.example.com/v1/`.

- **[Bun](https://bun.sh) on the agent's `PATH`.**
  The `dispatch` command runs on it.

## 1. Make an agent token

1. Sign in to Dispatch in your browser and open **Settings → Agent tokens**.

2. Choose **New token** and type a label.

3. Under **Projects for new token**, choose each project that the agent works in, 16 at most.

4. Choose **Create token** and copy the token.
   Dispatch shows it once.

Do not make the token read-only: Envoy refuses a session with a read-only token.

Keep the token in a file that only you can read:

```sh
mkdir -p ~/.config/dispatch-agent
(umask 077 && cat > ~/.config/dispatch-agent/token)
```

Paste the token, press Enter, and then press Ctrl-D.
This way the token is in no command line and not in your shell's history.

## 2. Get the command

In a session of Oh My Pi or Claude Code that has Envoy's plugin, the `dispatch` command is on the `PATH` already, and the plugin gives the session its id.
Continue with the two addresses in step 3.

For any other program, install the package that holds the command:

```sh
npm install --prefix ~/.local/share/dispatch-command @sjawhar/claude-envoy
export PATH="$HOME/.local/share/dispatch-command/node_modules/@sjawhar/claude-envoy/bin:$PATH"
```

`dispatch listen --help` prints the command's flags.
If it says that there is no such command, your copy is too old: run `npm install` again.

## 3. Tell the command who the agent is

Set these in the environment that the agent's commands run in:

```sh
export DISPATCH_URL=https://dispatch.example.com
export DISPATCH_TOKEN_FILE="$HOME/.config/dispatch-agent/token"
export DISPATCH_SESSION_ID=<an id of this conversation>
```

`DISPATCH_SESSION_ID` is the name under which Dispatch knows this one conversation of the agent.
It has 1 to 128 letters, digits, `_` and `-`.
If your program has an id for the conversation, use that.
Otherwise make one, for example with `uuidgen`.

- Give each conversation an id of its own.
  Of two that share an id, only one receives messages.

- Use the same id again when you continue a conversation.
  Envoy then brings what came in between, for three days.

Check the settings with `dispatch whoami`.
It prints the session and the person that the agent acts for.

## 4. Receive messages

Let the agent run this in the background for as long as it works:

```sh
dispatch listen --server wss://envoy.example.com/v1/
```

It says `Session <id> receives its messages from Envoy now.` once it is connected.
Then it prints each message on standard output, with the command that answers it.
What it says about itself goes to standard error.

Some programs wake the agent only when a background command ends.
There, let the agent start the command with `--until-message`:

```sh
dispatch listen --server wss://envoy.example.com/v1/ --until-message
```

It ends with status 0 once it has printed one or more messages.
The agent reads them and starts the command again.
No message is lost in between, and none is printed twice.

Messages to the session itself need no further flag.
To receive every event of an issue too, name the issue: `--follow 'notifications.dispatch.issue.ACME.ACME-12.>'`.
The session follows the topics that you name at its newest start, and no others.

The command keeps what it has printed, and the session's key, in `~/.local/state/dispatch`.
Keep that directory between two starts.

## When it stops or waits

The command gives its reason in one sentence on standard error, with a code.
It ends with status 1 when a repeat gives the same answer, and it goes on by itself when the cause can pass.

| Code | What happened | What to do |
| --- | --- | --- |
| `UNAUTHORIZED` | Dispatch does not know the agent token. | Check that the file holds the whole token. |
| `TOKEN_EXPIRED`, `TOKEN_REVOKED`, `AGENT_TOKEN_ENDED` | The agent token has ended. | Make a new one. |
| `PROJECTS_REQUIRED` | The token names no project that you can see. | Make one that names its projects. |
| `PROJECT_NOT_VISIBLE` | The token names a project that you can no longer see. | Make one without that project. |
| `READ_ONLY_TOKEN` | The token may only read. | Make one that may also write. |
| `MEMBERSHIP_HELD` | Dispatch has put your agents on hold. | Sign in to Dispatch in your browser, and start the command again. |
| `ACTOR_SESSION_MISMATCH`, `SESSION_TOKEN_INVALID` | This session id is not yours to use. | Take another `DISPATCH_SESSION_ID`. |
| `SESSION_TAKEN` | The id belongs to another session, or this session has lost its key. | Take another id, or start the command again after a quarter of an hour. |
| `SESSION_PROOF_INVALID` | Dispatch refused the command's signature twice. | Set the clock of your machine right. Check that `DISPATCH_URL` is the address at which Dispatch opens in your browser. |
| `NATIVE_PATH_REQUIRED` | Envoy does not take sessions from outside yet. | Start the command again some hours later. |
| `FEATURE_OFF` | This Dispatch has no Envoy for agents outside. | The agent can still read its work with `dispatch`. |

Status 2 means that an argument or a setting is wrong, or that the session has such a command already.

When the connection breaks, the command connects again and brings what it missed.
If messages can be missing, it says since when, so that the agent can look in Dispatch.

## End it

Stop the command, and the session receives no more messages.

To end the token too, revoke it under **Settings → Agent tokens**.
Dispatch then refuses it at once, and Envoy closes the connections that were opened with it within about ten seconds.
Revoke a token as soon as somebody else may have read it.

The command sends the agent token to Dispatch alone.
Envoy gets a token of its own, which lasts for minutes and works only with the session's key.
