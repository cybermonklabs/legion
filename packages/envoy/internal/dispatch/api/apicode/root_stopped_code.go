package apicode

import "net/http"

var (
	RootStopped                 = both("ROOT_STOPPED", http.StatusConflict, "A stop holds this root. Only a person can move it to todo.")
	ControllerTodoOnStoppedRoot = Condition{"controller Todo on a stopped project root"}
)
