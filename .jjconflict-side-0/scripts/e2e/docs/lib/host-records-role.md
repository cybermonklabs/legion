# lib/host-records-role.ts

`roleMessage` has the agent claim a role with its own tool, and sends messages to that role and never to the session.
They go through the listener's publish route, as a session's do: the stream captures no role topic.
One arrives while the session runs, one while its host is stopped, and one after the restart.
Each shows exactly once, and the session holds its role again after the restart.
The caller gives the way its host resumes and the way its rows are counted.
