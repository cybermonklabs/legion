package api

// 20270102035932 actor-image-probe: the image probe on an actor's launcher link. An actor's
// launcher says `probesImage: true` in its hello (`shimwire.LauncherHello.ProbesImage`), and on a
// link whose ack carried `actorFrames` it takes the new `launcher_probe_image{id, args, env,
// budgetMs}`: it runs its own executable's `probe-image` with args and `--role-namespaces` of a
// fresh directory of its own, in a fresh working directory, with its environment and env after it,
// stops the run once budgetMs has passed, and answers `launcher_probe_image_result{id, exitCode,
// ended, output, cut, error}`, output being the run's stdout and stderr together, base64 in the
// JSON line, cut at 512 KiB (`shimwire.MaxProbeImageOutputBytes`). Before the first role start in
// an actor whose template's image no probe has judged in this daemon's life, the actor runtime
// sends it and judges the output with the Agent Sandbox probe's judge; an image that fails refuses
// every start in an actor of its template, and a launcher whose hello lacks `probesImage` gets no
// role started.
//
// The floor does not rise: a warm pod's launcher and every role launcher are unchanged, and no
// HTTP shape moves. An older daemon ignores `probesImage` and sends no `launcher_probe_image`; a
// daemon of this release refuses starts in an actor whose launcher predates the probe rather than
// send it the frame, since an unknown frame ends the connection.
const actorImageProbeContract = 20270102035932

func init() {
	registerEntry(contractEntry{id: actorImageProbeContract, slug: "actor-image-probe"})
}
