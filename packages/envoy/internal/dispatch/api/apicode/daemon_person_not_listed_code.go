package apicode

import "net/http"

// DaemonPersonNotListed refuses a switch to private that leaves out the person for whom the project's Legion daemon signs in; the answer's person is their email.
var DaemonPersonNotListed = v2Only("DAEMON_PERSON_NOT_LISTED", http.StatusConflict, "The project's Legion daemon signs in for a person who is neither the project's owner nor on its list, so it would stop once the project is private. The answer's `person` is their email. The same request with `add_daemon_person` naming them adds them to the list and makes the project private.")

// DaemonPersonLeftOut is a switch to private of a project whose Legion daemon signs in for a person who would not see it.
var DaemonPersonLeftOut = Condition{"a switch to private that leaves out the person of the project's Legion daemon"}
