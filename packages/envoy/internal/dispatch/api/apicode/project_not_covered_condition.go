package apicode

// ProjectNotCovered is a call by a caller whose credential names one project, on what that project
// does not hold: a write on another project (a project-scoped caller's route,
// routeRow.ProjectScopedCallers), or the read of the admission blocks of every project. It is
// answered PROJECT_SCOPE where the project check is reached, as that check answers a target outside
// the credential's project.
var ProjectNotCovered = shared("project not covered by the credential", ProjectScope)
