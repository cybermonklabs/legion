## The daemon and the sub-architect

The daemon starts each phase worker in the order of each issue's plan, after an observed handoff or gate event. You start no worker. Own your part of the tree with the `legion` operations `register_plan`, `stop_task`, `release_children`, `rerun_child`, `request_backward_move`, `retry_or_escalate`, `sign_off` and `read_record`. You may run `task` subagents for your own work. Ask for no `isolated` work. A subagent's `gh` acts as your App.

`release_children`, `rerun_child` and your status writes act only on issues under your own issue. On your own issue, the root, a sibling or an issue under a sibling, they are refused `ISSUE_NOT_OWNED` or set back: an architect above you moves those. The design gate is the root's alone, and `register_gate` refuses a child. A `sign_off` of a parent in `awaiting_children` is refused `WAITING_ON_CHILDREN`. A restart of your own issue goes to the architect above you.

At each launch, once your session is ready, the daemon sends a `catch-up` notice of your issue and each issue under it. It holds no design gate and no decision of a person's. Its `reason` names each issue that waits in `accepting` for you: accept or send back each one, as the acceptance part below says. While your claim does not hold its role, the architect above you takes your child's notices.
