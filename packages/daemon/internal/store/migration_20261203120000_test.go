package store

// childArchitectSilentVersion is the version of 20261203120000_child_architect_silent, which adds
// claims.silent_reported_at, so a rollback's ways back can name it whatever lands beside it.
const childArchitectSilentVersion = 20261203120000

// childArchitectSilentRelease names the release whose way back the migration's header carries, as a
// failure to read that block names it.
const childArchitectSilentRelease = "the release that reports a silent child architect"
