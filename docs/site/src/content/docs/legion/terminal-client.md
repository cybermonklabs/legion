---
title: Run the harness in a terminal
description: Chat with a Legion harness session from Nori CLI or acp-tui, and reopen it after a restart.
sidebar:
  order: 8
---

Nori CLI 0.34.0 and acp-tui 0.12.0 are unmodified Agent Client Protocol (ACP) terminal clients.
Each starts `legion-harness run --stdio` and talks to it over standard input and output.
The harness keeps the conversation in PostgreSQL, so you can quit the client and reopen the conversation later.

## Prepare the harness

Put `legion-harness` and `legion-toolwrap` from the same release in one directory on your `PATH`.
Write a configuration file, for example `~/.config/legion/harness.yaml`:

```yaml
harness:
  postgres_dsn_file: /home/me/.config/legion/harness-dsn
  stdio_actor: person:me@example.com
  agents_dir: /home/me/.dotfiles/omp/agents
  gateway:
    agent: sol
```

Then prepare the database:

```sh
legion-harness migrate --config ~/.config/legion/harness.yaml
```

- `postgres_dsn_file` names a file, readable only by you, that holds the connection string of a database for the harness alone.
  PostgreSQL must be version 18 or later.
- `stdio_actor` is you, with your own email address.
  The harness refuses `--stdio` without it.
- `gateway.agent` is the agent definition in `agents_dir` that a new conversation runs.
- The harness also needs your model table, which serves each model the definition names.
  Put it under `harness.models` in this file, or add `--models-file <file>` to the agent command.
- The directory you start the client in is the conversation's workspace, where its tools run.

## Nori CLI 0.34.0

```sh
mkdir -p ~/.local/share/nori && cd ~/.local/share/nori
curl -fsSLO https://github.com/tilework-tech/nori-cli/releases/download/nori-v0.34.0/nori-0.34.0-linux-x86_64.tar.gz
echo "36f18841799b62ceb1e33f3eda57b3cf223bb25f0884a0b69ed6103b9237f9b6  nori-0.34.0-linux-x86_64.tar.gz" | sha256sum -c
tar -xzf nori-0.34.0-linux-x86_64.tar.gz
```

On arm64, use `nori-0.34.0-linux-arm64.tar.gz`, whose SHA-256 is `849c442d2380348f605ad1e357fb1dff804bb2b8f671654344f73ad70b4ef0c2`.
Put `~/.local/share/nori/nori` on your `PATH`, and add this entry to `config.toml` in your Nori home:

```toml
[[agents]]
name = "Legion"
slug = "legion"
distribution = { local = { command = "legion-harness", args = ["run", "--stdio", "--config", "/home/me/.config/legion/harness.yaml"] } }
```

```sh
nori -a legion           # start a conversation in this directory
nori resume -a legion    # reopen one: choose it in Nori's list
```

Enter sends a message, also during a turn, where it joins the running turn.
Esc cancels the turn, and Ctrl+C quits.
Nori's resume list comes from Nori's own store, so reopen from the same directory.

## acp-tui 0.12.0

acp-tui needs Bun 1.3.14 or later on your `PATH`.

```sh
npm install --prefix ~/.local/share/acp-tui acp-tui@0.12.0
export PATH="$HOME/.local/share/acp-tui/node_modules/.bin:$PATH"
acp-tui "$PWD" -- legion-harness run --stdio --config ~/.config/legion/harness.yaml
```

To reopen, use the Legion session id that acp-tui printed when you quit:

```sh
session='<Legion session id>'
acp-tui "--resume=$session" -- legion-harness run --stdio --config ~/.config/legion/harness.yaml
```

Enter sends a message, also during a turn, where it joins the running turn.
Esc twice cancels the turn, and Ctrl+D quits.

## In a conversation

`/compact` compacts the conversation, `/state` shows its state and `/history` reads a range of its recorded events.
Legion's own events, such as a compaction or a subagent's messages, appear as plain text.

## Reopen after a restart

Quitting the client or restarting the harness keeps the conversation.
Reopen it with Nori's resume list or acp-tui's `--resume`.
The harness replays it from its newest checkpoint, and you continue where it stopped.
A prompt that a client sends again after it reconnects is a second message in the conversation.

## Use an existing harness setup

To point a client at a harness setup you already run, add its files to the agent command.
Flags win over the configuration file:

```sh
legion-harness run --stdio --config ~/.config/legion/harness.yaml \
  --postgres-dsn-file ~/legion-harness/dsn \
  --models-file ~/legion-harness/models.yaml \
  --agents-dir ~/legion-harness/agents
```

Its database must be running, and the token files that its models file names must exist.

To check which definition a conversation runs:

```sh
legion-harness client --agent 'legion-harness run --stdio --config /home/me/.config/legion/harness.yaml' \
  '_dev.theorem.legion/state {"sessionId":"<Legion session id>"}'
```

The answer's `agentDefinition` holds the definition file's path and its SHA-256 digest.
