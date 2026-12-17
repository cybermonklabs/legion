package going

// unoffered.go holds the tools of Dispatch the command bar does not offer its model, each with its
// reason. The bar's agent (going/agent) leaves each out of what find_tools answers and refuses a
// call_tool or a plan's change that names one, with its reason; the server's catalogue build
// (internal/dispatch/api buildGoingCatalogue) refuses a tool of Dispatch that binds no route, that
// neither of its tables names and that this list does not name, so a new tool of Dispatch is
// served or named here, and never found by the model and refused when it calls it.

// UnofferedTools is each tool of Dispatch the command bar does not offer its model, by its spec's
// name, with the reason: code, a refusal of a call that names it and a reviewer read it, and no
// tool spec or prompt the model is given says it.
var UnofferedTools = map[string]string{
	"dispatch_api":                 "sends generic requests by path; the command bar uses the tool for each route instead",
	"dispatch_spec_source":         "names, lists or removes a project's spec sources by an action; the command bar uses the tool for each route instead",
	"dispatch_architecture_source": "names, lists or removes a project's architecture sources by an action; the command bar uses the tool for each route instead",
	"dispatch_delivery_rank":       "reads a project's delivery rank with the route's whole body as one argument; the command bar uses dispatch_read_delivery_rank, the tool for that route, instead",
	"dispatch_followers":           "prints a comment thread's followers or an issue's subscribers in lines the dispatch command writes from its own reads; the command bar uses dispatch_list_comment_followers and dispatch_list_issue_subscribers, the tools for those routes, instead",
	"dispatch_artifact_rename":     "renames a document named by its issue or project and its slug, filename or id; the command bar uses dispatch_rename_document, the tool for that route, instead",
	"dispatch_artifact_delete":     "deletes a document named by its issue or project and its slug, filename or id; the command bar uses dispatch_remove_document, the tool for that route, instead",
	"dispatch_artifact_restore":    "restores a document named by its issue or project and its slug, filename or id; the command bar uses dispatch_restore_document, the tool for that route, instead",
}
