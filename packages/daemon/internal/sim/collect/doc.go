// Package collect reads a recorded window of a Legion project's work and writes it as the raw
// directory that internal/sim/raw's Build turns into a window file. It is the one package of the
// simulator that reads a network and runs another program: every request it sends to Dispatch and
// to GitHub's REST API is a GET, and every git command it runs reads a clone the caller gives it
// with no transport at all (protocol.allow=never, GIT_NO_LAZY_FETCH=1), so a collection only
// reads, and a head or a commit no clone holds is an input the window lacks rather than a fetch.
//
// The daemon's and the launcher's lines, the provider's minutes and git's objects are not the
// command's to gather: a log export is made with a POST to Cloud Logging and a fetch sends a POST
// to GitHub, so an operator gathers all three outside the command and gives the files and the
// clones to it. The simulator's page gives the export and the fetch as commands of their own, and
// the provider's minutes as the shape of the file a deployment writes from its own record, which
// no command of this repository makes. GitWants prints what a window needs of git that the
// clones given do not answer — each repository no clone holds, each commit none of them holds,
// and, of a clone made without file contents, each merge the git phase will make in it — so
// that gathering is one clone and one fetch.
//
// Capacity facts come from the ci-reading.py bundle, not from this collector. A collection sends
// only native reads, writes no capacity file and holds no pull request population. A resume
// refuses a marker naming any legacy capacity member, even with an empty or null value, before
// any request or directory change.
//
// The local readers still accept capacity files in committed or previously collected raw
// directories. They keep the recorded census repository, discovery scope, page provenance,
// candidate identities and completion status; no population is inferred where none was recorded.
//
// `legion-sim capacity inputs --raw <dir> --window <file> --git-dir <clone> --out <file>`
// binds the collected facts to that window, reads local immutable files without transport,
// and writes a strict versioned gzip JSON input. It performs no network reads. Its selection
// facts are the one decision it makes: SelectionGit answers the capacity selection's git
// questions of each clone (internal/sim/capacity/selection's Repository) with the same
// transport-free reads, so the selection itself runs no program, and the only objects it writes
// into a clone are the ones a selection prepares locally: a merge's tree, a model commit with a
// fixed identity and a copy's reversed base. Unavailable evidence remains explicit.
package collect
