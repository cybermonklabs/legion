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
	At         int64  `json:"at_ms"`             // when the program took the request, in milliseconds
	Program    string `json:"program"`           // who decided: cipher or envoy-login
	Release    string `json:"release,omitempty"` // the commit that the program was built from
	Hub        string `json:"hub,omitempty"`     // "native" at the new servers
	Connection string `json:"connection"`        // the hub's public key for this connection alone
	Server     string `json:"server"`            // the id of the hub's server
	Kind       string `json:"kind"`              // session, service, clickhouse, program or none
	Name       string `json:"name,omitempty"`    // the connection's name, where it was let in
	User       string `json:"user,omitempty"`    // the user that a service or a program asked for, where it was let in
	Person     string `json:"person"`
	MemberKind string `json:"member_kind"`
	Reason     string `json:"reason"`
	Answer     string `json:"answer"`              // Yes, or the label of the refusal
	Undecided  bool   `json:"undecided,omitempty"` // no answer of this program's own: something could not be read, asked or sent in time
	Unread     string `json:"unread,omitempty"`    // let in without what could not be read: "ends", "labels" and "hold", with a space between
	Account    string `json:"account,omitempty"`   // the NATS account that it was put in
	Rights     string `json:"rights,omitempty"`    // a hash of what it may do by the key of the labels, "" where that key is not read
	Labels     string `json:"labels,omitempty"`    // a hash of its labels but for link and list
	Path       string `json:"path,omitempty"`      // the session's path
	Link       string `json:"link,omitempty"`      // the label of the stored path, "" where none is stored
	List       string `json:"list,omitempty"`      // the label of the held list, "" where none is held
	Lasts      int64  `json:"lasts_s,omitempty"`   // the longest that this login could last, before the draw
	Level      int    `json:"level"`
	Took       int64  `json:"took_ms"`
}
