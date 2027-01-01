package apicode

// ProjectNotCovered is a write by a caller whose credential names one project, on a project it does
// not name (a project-scoped caller's route, routeRow.ProjectScopedCallers), answered PROJECT_SCOPE
// where the project check is reached, as that check answers a target outside the credential's
// project.
var ProjectNotCovered = shared("project not covered by the credential", ProjectScope)
