package api

// 20270102050032 actor-seed: the copy of a controller's old Sandbox disk into its actor. An actor's
// launcher says `seeds: true` in its hello (`shimwire.LauncherHello.Seeds`). To such a launcher
// only, on an actor link acknowledged with `actorFrames`, the daemon may send `launcher_seed`
// (`shimwire.LauncherSeed`): one part of a tar stream, `{id, seq, data, last}`, the parts of one id
// in order from seq 0, each data at most 256 KiB, the last marked `last`. The launcher writes the
// parts to a file on its volume and, at the last part, unpacks the whole stream into `/legion`
// (refusing an entry that leaves it, and making no device), removes the file, and answers
// `launcher_seed_result` (`shimwire.LauncherSeedResult`) of that id: `ok` with the sha256 of every
// byte of the stream, its regular files and its bytes, or `error`. A stream that does not begin at
// part 0, skips a part, or arrives before the volume is mounted is refused and unpacks nothing; a
// part of another id drops the stream before it.
//
// The floor does not rise: the daemon sends `launcher_seed` only to a launcher whose hello says
// `seeds`, so an older launcher never sees it, and an older daemon never sends it. A daemon that
// moves a project whose controller actor's launcher lacks `seeds` holds the move of the controller's
// old Sandbox and keeps it. No HTTP shape moves.
const actorSeedContract = 20270102050032

func init() {
	registerEntry(contractEntry{id: actorSeedContract, slug: "actor-seed"})
}
