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
// A collection that names a census repository (Config.CensusRepository, --census-repository)
// also reads the capacity facts of each repository it reads: all-event runs, every attempt's
// jobs and steps, check runs with filter=all, pull request commits, reviewer permissions at read
// time, branch activity, the workflow list, checkout lines, immutable workflow files and
// CODEOWNERS. Of that one repository alone it discovers every pull request: the base-filtered
// census and an unfiltered created-order inventory through its last page, each inventory
// response kept with its actual request, Link header, next path and read time in one atomic raw
// JSONL file. A current base or an updated_at timestamp is not a historical-membership decision.
// The census repository may be named by any name GitHub answers for it: the collection resolves
// it as it resolves every repository name, before it writes anything, and its marker
// (collect.json) and manifest (raw.json's census_repository) record the canonical name. A resume
// is held to that name: one that names the same repository by any of its names carries the
// directory on, and one that adds, drops or changes it is refused and leaves the directory as it
// was.
//
// A collection that names no census repository sends only the reads a collection sent before
// there were capacity facts, writes no capacity file of a repository its inputs name, and holds
// no pull request population: its capacity input's pull_request_discovery is not_collected. A
// repeatable --occupancy-repository reads another repository's runs and jobs, and nothing else,
// with or without a census repository, and enables no capacity read of any other repository.
// Optional capacity files leave raw format 1 and baseline window format 3 unchanged.
// The capacity input's pull_request_discovery carries the census repository alone as its scope,
// page provenance, candidate identities and a derived completion status. A complete empty
// inventory remains known empty. Unknown historical base membership is not inferred from the
// current base or an unlabelled base-change event.
//
// When DISPATCH_PROXY_SOCKET is configured, Dispatch reads use plain HTTP over that Unix
// socket, with no bearer or DPoP header and no token-file read, whether or not the collection
// names a census repository. dispatch proxy supplies authentication and the upstream URL
// prefix. A configured socket failure does not fall back to direct HTTP. Without a socket, the
// existing Dispatch URL and file token are used.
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
