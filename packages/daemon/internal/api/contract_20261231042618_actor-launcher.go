package api

// 20261231042618 actor-launcher: the launcher's side of an Agent Substrate actor. `legion launcher
// --actor` is PID 1 of an actor in the roles-dir form with no role: it reads the actor's name and
// UID from its SystemInfo files, gets the actor token from the egress gateway's token route
// (GET <origin>/v1/actor-token), and says hello with it, `actor: true`, the actor's name as its
// sandbox and its UID as its pod UID, and no role (`shimwire.LauncherHello.Actor`). The daemon
// answers with `launcher_adopt` marked `actor: true` (`shimwire.LauncherAdopt.Actor`), whose
// Validate differs in three rules: it may carry no provision file, a role that carries a launcher
// token is refused, and a controller actor's adoption, whose one role is the controller, may name
// no repository, and then no default branch or provision command. The launcher takes its roles
// from that adoption, writes each role's gh files and no launcher token, and each role says hello
// with the actor token. `launcher_hello_ack` gains `actorFrames` (`LauncherHelloAck.ActorFrames`):
// a daemon that sets it takes the new `launcher_drain` on the actor link, and may send the new
// `launcher_saved_list` there. The launcher answers that, at any time after its hello, with
// `launcher_saved_list_result`: the saved reports of its roles with no final answer (in each role's
// XDG_STATE_HOME, `/legion/scratch/state/<slot>`, each `agent/saved/<key>.json` report with no
// `<key>.answer.json`), by slot and key, the request files it could not read and the slots that
// are symbolic links, as paths relative to `/legion/scratch/state`, and an error when the list is
// incomplete, each list cut at 512 entries.
// On SIGTERM an actor's launcher sends `launcher_drain{reason: "sigterm", activeTurns}`, counting
// the roles whose agent run has a turn running, and keeps every role running; SIGINT stops it.
//
// The floor does not rise: no daemon of this release runs actors yet (`runtime: actors` refuses to
// start), and every pod's command lines, frames and environment are unchanged. An older daemon
// refuses an actor hello, since no Sandbox has the actor's name, and sends no
// `launcher_saved_list`; a launcher whose ack lacks `actorFrames` sends no `launcher_drain`, since
// an unknown frame ends the connection. A warm pod's launcher takes no `launcher_saved_list`. No
// HTTP shape moves.
const actorLauncherContract = 20261231042618

func init() {
	registerEntry(contractEntry{id: actorLauncherContract, slug: "actor-launcher"})
}
