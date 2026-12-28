package apicode

// DeliveryRankOfAnotherProject is a read of a project's delivery rank by a credential scoped to
// another project, which may read only its own project's line, a public project's included (POST
// /api/v2/projects/{key}/delivery-rank), answered PROJECT_SCOPE.
var DeliveryRankOfAnotherProject = Condition{"delivery rank of another project"}
