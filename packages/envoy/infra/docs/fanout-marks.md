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

For each session the command prints the mark that it read and writes the end on the condition that the mark is still that one.
Then it reads the mark back and prints what the store holds.
Where a mark has changed before the write, it writes nothing for that session.
Where the owner has set the next mark before it is read back, that mark stands.
In both cases the command goes on with the next session and exits 1 at the end: run it again.

## Close the wait for an owner that is gone

```sh
envoy-infra fanout marks complete --owner-is-gone --servers <urls> --token-file <path> <owner>
```

After a loss, the store of marks starts empty.
Until an owner has written its marks again, nobody knows which of its sessions are suspended, so all of them keep their roles.
An owner that is down for good would hold them back without end.
The series `envoy_role_service_roles_held_back` of the role service says for each owner how many roles that are held now wait so.
This command writes the owner's `complete` key: from then on, a session of this owner without a mark is one that is not suspended.

An owner that comes back writes its own key once its marks are right, so do not use the command for one that is only restarting.
After a loss the store holds no key of any owner, and a wrong name looks the same, so the command warns where it finds none of this owner.
The name has to be one of `ENVOY_MARK_OWNERS`.
The command prints each mark of the owner that still stands.
Those go on counting, and `marks end` ends them.

## Exit codes

0 when the store holds what the command is for, 1 for a refusal or a failure, and 2 for a wrong call.
