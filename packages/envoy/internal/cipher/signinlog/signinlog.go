// Package signinlog is the form of the log line that holds what one program decided about one sign-in at the
// NATS hub. The login's code writes it, and a comparison of two programs reads it.
package signinlog

// Message is the message of a log line that holds a Line, and Member the line's member that holds it.
const (
	Message = "natscallout: decided a sign-in"
	Member  = "sign_in"
)

// Yes is the Answer of a sign-in that was let in.
const Yes = "yes"

// Line is what one program decided about one connection at the hub. It holds no token, proof or password.
type Line struct {
	At         int64  // when the program took the request, in milliseconds
	Program    string // who decided: cipher or envoy-login
	Release    string // the commit that the program was built from
	Hub        string // "native" at the new servers
	Connection string // the hub's public key for this connection alone
	Server     string // the id of the hub's server
	Kind       string // session, service, clickhouse or none
	Name       string // the connection's name, where it was let in
	User       string // the user that a service asked for, where it was let in
	Answer     string // Yes, or the label of the refusal
	Undecided  bool   // no answer of this program's own: something could not be read, asked or sent in time
	Unread     string // let in without what could not be read: "ends", "labels" or "ends labels"
	Account    string // the NATS account that it was put in
	Rights     string // a hash of what it may do
	Labels     string // a hash of its labels but for link and list
	Path       string // the session's path
	Link       string // the label of the stored path, "" where none is stored
	List       string // the label of the held list, "" where none is held
	Lasts      int64  // the longest that this login could last, before the draw
	Level      int
	Took       int64
}
