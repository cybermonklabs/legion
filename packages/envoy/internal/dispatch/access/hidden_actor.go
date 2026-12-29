package access

import "strings"

// HiddenActorClause keeps SQL attribution decisions equal to DispatchWorkflowActor.HiddenFrom.
// Viewers covered by SeesEveryRow need no project list, which can be incomplete for them.
// A document with no project keeps its attribution; its reader does not apply this clause.
func HiddenActorClause(actorExpr, sourceExpr, viewerParam string) string {
	hidden := func(project string) string {
		project = "coalesce(" + project + ", '')"
		return "(" + project + " <> '' and " + project + " <> coalesce((" + sourceExpr + "), '') and not " + ProjectClause(project, viewerParam) + ")"
	}
	actor := "(" + actorExpr + ")"
	projects := []string{
		actor + "->>'project'",
		"substring(" + actor + "->>'id' from '^legion-daemon:(.*)$')",
		"substring(" + actor + "->'act'->>'session' from '^legion-daemon:(.*)$')",
	}
	for index, project := range projects {
		projects[index] = hidden(project)
	}
	return clause("HiddenActorClause", "(case when "+ViewerFlag(viewerParam, "all")+" or ("+ViewerFlag(viewerParam, "open")+" and not "+ViewerFlag(viewerParam, "private")+") then false else "+actor+"->>'kind' = 'session' and ("+strings.Join(projects, " or ")+") end)")
}
