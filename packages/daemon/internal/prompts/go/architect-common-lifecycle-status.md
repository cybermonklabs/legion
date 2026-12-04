
Never change an issue's lifecycle status yourself (`dispatch issue-update` with a `--status`), except in the cases below. `release_children`, `rerun_child`, `sign_off`, and a root architect's `close_root` move an issue through the daemon. The first case is a child that you own. Your `done`, `backlog`, `icebox` or `triage` on a child that you own takes effect, and the rules for ending a child above say when to write each. Every other status that a session of the tree writes is set back, because that session holds a claim in the tree. The rule of `skill://dispatch` that says never to write the status of a `legion`-labelled issue, or of an issue under one, does not cover your move of a child that you own. The daemon sets back each of these writes by a session of the tree:

- a status that moves the workflow, and `todo`
- any status on the tree root
- any status that a phase worker writes
- a status that a child's architect writes on its own issue
- a status that an architect writes on an issue that it does not own

On another tree's running root a status you write is undone too, and that root's architect gets a `status-reasserted` notice. On a child of another tree, or on a root waiting for the first slot of its generation or lingering, the daemon takes it for a person's move: `sessionStatusWrite` acts only for a session that claims the issue's tree, or for an admitted root. The second case is a child you filed and have not released. The daemon records a child only at its release and re-asserts nothing on it, so the rules above end it too.
