# lib/host-records-later-copies.ts

Schedules of the relay proof about a person's message that comes again, comes changed or comes late.
Each is written once against a small session interface; `host-records-pi-later-copies.ts`, `host-records-codex-later-copies.ts` and `host-records-claude-later-copies.ts` open the sessions.
None holds a step of the plugin, so they run on the plugin as it ships.
On Claude Code each runs in a terminal, and with `-by-bridge` in a Legion pane.

`upgrade/other-mode-after-the-upgrade` starts on the released build (`--base`).
There a person's Send and Aside show, a side question is answered two times, a Stop takes a message back, and a command starts and does not end.
After the upgrade a person sends each again through Dispatch, in the other of Send and Aside.
The two that had shown must not show again, the side questions and the message that was taken back must show once, and the command must not run again.
After a restart each copy comes once more, and nothing changes, also not what Dispatch tells the sender.
Codex takes no Stop and no command from Dispatch, so those two parts are absent there.

`upgrade/killed-at-the-take` starts on the released build too.
That build saves a note of a person's message before it asks Dispatch for the turn, so the session's own route to Dispatch leaves that question open, and the host is killed there.
After the upgrade a person sends the message again, in the same mode and in the other one, once beside the first send, which comes again by itself, and once with the first send deleted from the stream.
Nobody had seen the message, so it must show, at most two times, and a restart changes nothing.

`handled/command-delay-restart` and `handled/command-delay-store` run on Oh My Pi and Claude Code.
Each starts with a short positive control: Dispatch gives the host a counted command, and its accept answer waits at the host's HTTP route.
One kills the program there and starts it again; the other locks its real record store before releasing the answer.
The short control must execute once.
The long case keeps the program down or its store locked for 120 real seconds.
It must never execute, Dispatch must say `not_sent`, and no card may show, also after a restart and a repeated copy.
Oh My Pi's real `!` command must return its counted output to Dispatch.
Claude Code's command has a file of its own for each counter mark; the count proves the effect and Dispatch must report that it ran.
For a command that waits, one "still running" notice may precede its one final result.
The short control must still have exactly one effect after all later restarts and replays.

`handled/command-delay-turn` runs only on a host that keeps a command back until its running turn ends.
It keeps that turn active for 600 real seconds and then requires exactly one command effect.
Oh My Pi has no such deferred command, so this schedule is not registered there.
The scope and the accepted-command no-card rule are recorded in dispatch://INFRA-8612/comment/968231fb-9cca-4cd8-ab5c-cfe54503eb39.

`upgrade/killed-after-the-hook` is the same on Codex, with a later kill.
The message comes during a tool call, so the released build's hook prints it as context, saves the note that it was taken, and ends, and only then does Codex write the line.
Codex is frozen while the hook runs, and killed once the note stands.

`upgrade/killed-after-the-note` is the later kill on Claude Code, at a terminal and through the bridge.
Everything of the session is frozen the moment the released build's note stands, for a message to an idle agent and to one at work in turn, until a try finds no line of it.

`stop/retried-then-stopped` runs on a host that takes a Stop.
The agent works, a person sends a message and sends it again in another mode, and then presses Stop.
The Retry is a card in the conversation, or a side question that has its answer, while the first send still waits.
Dispatch must not say of an attempt that it was taken back when the agent had it.
With `HOST_RECORDS_STAYS_ON_BASE=1` the released plugin runs instead.

`stop/stopped-while-asking` presses Stop while the host still waits for Dispatch's yes to take a message as a turn.
The session's own route holds the question back, and in a second order only its answer.
The Stop's answer names the message, and it shows neither then nor after a restart.

`stop/behind-a-picture` holds a message behind another one whose picture still loads.
A Stop must take back both, whether the second is a person's words or a command.
Without a Stop, a command whose words are corrected while it waits runs once, also where the corrected copy waits behind a second picture.

`handled/corrected-words` changes a person's words in Dispatch.

- After the agent saw them: a comment on an issue that mentions the session, its edit, and its Retry, all by Dispatch's own routes.
  All attempts of one mention share a key, so the stream drops the Retry in either mode, and the schedule hands its frame to the host itself.
  The corrected words show once, and the older ones do not come back.
- The same with a kill between the corrected row and its record.
  Then a copy with the older words may show once.
- Before the session had them, with a comment on an issue: Envoy holds the mail during its edit by Dispatch's own route.
  Each line of it is a card.
- Before the session took them, once with words and once with a command.
  Dispatch lets nobody edit a direct message, so the schedule sets the words and the time in the scratch Dispatch's database; Dispatch's own accept then hands them out.
  The corrected words show once as the person's own, and at most once more as a card; the corrected command runs once, and the one before the correction never.

`handled/late-while-dispatch-is-away` brings a person's late message, with a message of another session behind it, while the session's own route to Dispatch answers `401`, answers `503`, or does not answer.
Each of the three has a session of its own, and in each the message is late in three ways:

- it is old: Envoy holds the mail, and the attempt is moved two minutes back in the scratch Dispatch's database, past the minute in which Dispatch gives a session the turn

- the host had begun with it while the agent worked, and was killed before it showed, so only Dispatch can say what became of it

- the host had begun with it and was killed, then Dispatch stays away for 150 real seconds, with a counted command and a `/compact` behind it where the host supports them

Before any of it, a person sends one `/compact` through Dispatch while Dispatch answers, and it must really run once: the same route as the late one, so a host that cannot run it there fails.
Oh My Pi must send a marked compaction request to the scripted model and save a compaction entry.
Claude Code must run its manual `PreCompact` hook, send the marked compaction request and save a new boundary with its linked summary.
The later command and `/compact` must have no effect while Dispatch is away, after it returns, or after a restart and a repeated copy.

The later message must show within 45 seconds.
The late one can show at once or wait for Dispatch, but while it has not shown, Envoy must keep it.
Once Dispatch answers, it must have shown once, also after a restart: as a card, or, at Claude Code's terminal and after the short outage alone, as the person's own words.
Neither late command may run.
These late commands were not accepted in time, unlike the accepted commands in the delay schedules.

`handled/retry-with-its-own-key` sends a Retry as Dispatch will send it once each attempt has a key of its own: the same message, a new event, the attempt's number, and that number at the end of the key.
Once for a message and once for a comment that the agent saw, with the same words, it must show as a card.
A Retry under the first key must stay hidden, and after a restart nothing changes.

`handled/side-question-while-away` is Oh My Pi's alone.
The program opens another session, a person asks the first one a side question, and the program comes back.
The question must show once, as a card, and must not run.

`other-mode-after-the-upgrade.jsonl`, `corrected-words.jsonl` and `late.jsonl` hold the counts and times of each step.

**Controls:** `HOST_RECORDS_STAYS_ON_BASE=1` leaves `other-mode-after-the-upgrade` on the released build, where the two messages show again.
A session that keeps later mail behind the late message fails the 45 seconds.
