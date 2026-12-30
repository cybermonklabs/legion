package apicode

// CIReconcilePassWindowReversed is a read of the CI reconcile passes whose from is not before its
// to (GET /api/v2/ci-reconcile-passes), answered INVALID_QUERY.
var CIReconcilePassWindowReversed = Condition{"ci reconcile pass window reversed"}
