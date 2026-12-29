# `envoy-infra fanout marks`

[Envoy infrastructure](../README.md)

An owner, the runtime that runs agents, keeps a mark on the session of each agent that it suspends.
While a mark stands, the session keeps its roles and its list of topics, and no other session can take a role from it.
Two commands do for an owner what it does not do itself.
Both take an operator's token (`--token-file`), or the nkey seed of a static user (`--seed-file`).

## End marks

```sh
envoy-infra fanout marks end --servers <urls> --token-file <path> <owner> <session>...
```

Use it for sessions whose marks stand although their agents will not run again, and before a session moves back while fan-out is down.
It needs neither fan-out nor the read service.
Each session then loses the roles that its mark kept.
If the owner still runs and still holds an agent as suspended, it starts the agent in its next pass.
If it comes back later, it does so then, however long it was away: the end stays until the owner has written its own over it.

For each session the command prints the mark that it read and writes the end on the condition that the key is still the same.
Then it reads the key back and prints what the store holds.
A session without a mark gets an end too, with a warning, since the servers can have lost the mark of a suspend.
So does one whose mark has ended already: what shows can be the end of an earlier suspend, from before the mark that is lost.
A second run does no harm.
Where the store has no room for the end, or the key has changed before the write, the store does not take the end.
Where the owner has set the next mark before the key is read back, that mark stands.
In each of these cases the command says what the store holds, goes on with the next session and exits 1 at the end: run it again.

Ten seconds after its last write, the command looks at each of these keys once more.
The servers can lose an end without a word, and a mark that was already on its way can then land in its place.
Where a mark stands again, the command says so and exits 1: run it again.
An end that is lost later than that, before its owner has saved it, leaves the mark standing, and nothing tells of it.

An end takes the answers of fan-out and the role service along that name the mark.
An answer to another mark of the session stays until the owner has ended that one too, or until an operator says that the owner is gone.

## Close the wait for an owner that is gone

```sh
envoy-infra fanout marks complete --owner-is-gone --servers <urls> --token-file <path> <owner>
```

After a loss, the store of marks starts empty.
Until an owner has written its marks again, nobody knows which of its sessions are suspended, so all of them keep their roles.
An owner that is down for good would hold them back without end.
This command says in the owner's `complete` key that the owner is gone.
From then on, a session of this owner without a mark is one that is not suspended, also where the servers have lost its mark.
Fan-out and the role service then remove each answer whose mark does not stand, so nothing tells any more of mail that waits for such a session.

Use the command only for an owner that never comes back, not for one that restarts.
One that comes back all the same takes that word away in its first pass, and starts each agent that it has as suspended without its mark.
Until then none of its agents can be suspended.
After a loss the store holds no key of any owner, and a wrong name looks the same, so the command warns where it finds none of this owner.
The name has to be one of `ENVOY_MARK_OWNERS`.
The command prints each mark of the owner that still stands.
Those go on counting, and `marks end` ends them.

## A reader that stands still

An owner has a fixed reader in the store of marks, and one in the store of each of the two answers.
A reader stops before a block of the store that its own server cannot open, and everything behind stays unseen.
The owner's program then tells the owner, the stream, the reader, how many values the reader has to bring, and the number of the last one that it brought.
It tells that again until the reader has nothing left to bring.

Until then, the owner does not find a mark that none of its records names.
No process of an owner leaves such a mark, so there is one only where the owner's database has lost a record or the servers have lost the end of a mark.
If its agent has crashed, no other session can take over the roles of that session.
The agents that the owner has suspended still wake, since it looks at the keys of each one by itself.

The report names one of these readers.
Each step below takes its stream and its reader from the report.

| Stream | Reader | Keys |
| --- | --- | --- |
| `KV_envoy_session_marks` | `marks-<owner>` | `mark.<owner>.*` and `complete.<owner>`: the owner's marks |
| `KV_envoy_fanout` | `marks-<owner>` | `mail.<owner>.*`: the answers of fan-out |
| `KV_envoy_role_succession` | `marks-<owner>` | `roles.<owner>.*`: the answers of the role service |

Steps 1 and 2 need the login of an operator of NATS, and steps 3 and 4 the login with which `fanout marks end` runs.
No login of an owner has these rights.

1. Find the server that leads the reader:

   ```sh
   nats consumer info <stream> marks-<owner>
   ```

2. Let another server lead it:

   ```sh
   nats consumer cluster step-down <stream> marks-<owner>
   ```

   If that server can open the block, the report ends, and the owner finds each hidden mark by its next pass.

3. If the report goes on, ask the leader of the stream for the first value that the reader did not bring.
   Its number is above the one in the report:

   ```sh
   nats req '$JS.API.STREAM.MSG.GET.<stream>' '{"seq":<number + 1>,"next_by_subj":"$KV.<bucket>.<keys>"}'
   ```

   The bucket is the stream's name without `KV_`.
   If the leader finds nothing, it cannot open the block either.
   Fan-out's log then names the owner and the session of each mark that it cannot read, and `envoy_unreadable_subject_total` counts them.

4. If a mark stands whose agent is gone, end it with `fanout marks end`.

5. The server of step 1 has a damaged copy of the stream.
   Repair that copy before the server leads again.

## Exit codes

0 when the store has taken this command's own write, or already says that the owner is gone, 1 for a refusal, a failure or a write whose answer was lost, and 2 for a wrong call.
