---
title: Run the harness in a terminal
description: Start and reopen a Legion harness conversation from Nori CLI or acp-tui.
---

Nori CLI and acp-tui are unmodified Agent Client Protocol (ACP) clients. Each starts `legion-harness` as a local process and talks to it over standard input and output. The harness stores the conversation in Postgres, so you can quit the client and reopen the conversation.

## Prepare the harness

Put `legion-harness` and `legion-toolwrap` on your `PATH`, in the same directory. Use a Postgres database for the harness alone, not the Oh My Pi sessions database. In the harness configuration, set:

```yaml
harness:
  postgres_dsn_file: /home/me/.config/legion/harness-dsn
  stdio_actor: person:me@example.com
  agents_dir: /home/me/.dotfiles/omp/agents
  gateway:
    agent: sol
```

Use your own lowercase email address. The `stdio_actor` owns new conversations and identifies the sessions you can list and read. Keep the database connection string in the file named by `postgres_dsn_file`, readable only by your account. The configuration also needs a `harness.models` table that can serve the model your agent definition names. Run `legion-harness migrate --config /home/me/.config/legion/harness.yaml` to prepare the database.

The client sends your current project directory when it creates a session. The default agent in `harness.gateway.agent` supplies the model, and tools run in the project directory. Use the same config and project directory when you reconnect.

## Nori CLI 0.34.0

Install `@noriagentic/cli@0.34.0` into a private tool directory with `npm install --prefix "$HOME/.local/share/legion-terminal-tools" @noriagentic/cli@0.34.0`. Add that directory's `node_modules/.bin` to your `PATH`. Put this entry in `config.toml` under your Nori home:

```toml
check_for_update_on_startup = false

[[agents]]
name = "Legion"
slug = "legion"
distribution = { local = { command = "legion-harness", args = ["run", "--stdio", "--config", "/home/me/.config/legion/harness.yaml"] } }
```

From your project directory, run `nori -a legion`. Press Enter to send a prompt or steer the current turn, Esc to cancel the turn, and Ctrl+C while idle to quit. To reopen, run `nori resume -a legion` in the same directory and choose the conversation. The picker lists Nori's local conversations. If you pass an identifier to `nori resume`, use the identifier that Nori printed when you quit, not the Legion session identifier.

After reconnecting during a turn, Nori 0.34.0 can keep showing `esc to interrupt` after the tool finished and the harness ended the turn. Check `/state`: if there is no open turn and no open tool call, send the next prompt normally. In the terminal kit's recovery run, the same tool reported `completed`, the next prompt received `end_turn` in the original session, and Ctrl+C quit normally despite the earlier indication. Do not use that indicator alone to decide whether to cancel work.

## acp-tui 0.12.0

Install `acp-tui@0.12.0` with `npm install --prefix "$HOME/.local/share/legion-terminal-tools" acp-tui@0.12.0`. Put Bun 1.3.14 or later and the tool directory's `node_modules/.bin` on your `PATH`. From the project directory, run:

```sh
acp-tui "$PWD" -- legion-harness run --stdio --config /home/me/.config/legion/harness.yaml
```

Press Enter to prompt or steer, Esc twice to cancel the turn, and Ctrl+D to detach. The client prints a resume command with the Legion session identifier. There is no positional project directory when you supply `--resume=<id>`:

```sh
acp-tui --resume=<id> -- legion-harness run --stdio --config /home/me/.config/legion/harness.yaml
```

To look up identifiers independently, use `legion-harness client --agent 'legion-harness run --stdio --config /home/me/.config/legion/harness.yaml' 'session/list {}'`. The list contains workspace sessions that the configured actor can read; it does not include subagents.

## What reopen does

The harness loads the latest checkpoint and the events that follow it. A checkpoint holds the context that survived compaction, so this is not necessarily the entire original transcript. Use `/history <from> <to>` to read a range of recorded events. Use `/state` to see the session state or `/compact` to request compaction.

Cancel interrupts the current turn. Detach closes the client connection without requesting that the session end. Reopening does not resend a previous prompt. If you type the same prompt again, the harness records it as new input.
