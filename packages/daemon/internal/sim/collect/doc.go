// Package collect reads a recorded window of a Legion project's work and writes it as the raw
// directory that internal/sim/raw's Build turns into a window file. It is the one package of the
// simulator that reads a network and runs another program: every request it sends to Dispatch and
// to GitHub's REST API is a GET, and every git command it runs reads a clone the caller gives it
// with no transport at all (protocol.allow=never, GIT_NO_LAZY_FETCH=1), so a collection only
// reads, and a head or a commit no clone holds is an input the window lacks rather than a fetch.
//
// The daemon's and the launcher's lines, the provider's minutes and git's objects are not the
// command's to gather: a log export is made with a POST to Cloud Logging and a fetch sends a POST
// to GitHub, so an operator gathers both outside the command and gives the files and the clones
// to it (the simulator's page gives each as a command of its own). GitWants prints the heads a
// window needs that the clones given hold none of, so that gathering is one fetch.
package collect
