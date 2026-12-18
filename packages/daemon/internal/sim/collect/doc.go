// Package collect reads a recorded window of a Legion project's work and writes it as the raw
// directory that internal/sim/raw's Build turns into a window file. It is the one package of the
// simulator that reads a network and runs another program: every request it sends to Dispatch and
// to GitHub's REST API is a GET, the one other request it sends is the POST of a GraphQL query to
// GitHub's /graphql, whose body it refuses to send where it holds a mutation or a subscription
// (RefusedQuery), and every git command it runs reads a clone the caller gives it with no
// transport at all (protocol.allow=never, GIT_NO_LAZY_FETCH=1), so a collection only reads, and a
// head or a commit no clone holds is an input the window lacks rather than a fetch.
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
package collect
