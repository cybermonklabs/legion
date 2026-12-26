package treelifecycle

const barrierCensus = `
internal/treelifecycle/lifecycle.go BindWork treelock.RequireTrees(treelock.RequireTrees)
internal/treelifecycle/lifecycle.go CheckReservation treelock.RequireTrees(treelock.RequireTrees)
internal/treelifecycle/lifecycle.go ConfirmCleanup treelock.RequireTrees(treelock.RequireTrees)
internal/treelifecycle/lifecycle.go Open treelock.RequireTrees(treelock.RequireTrees)
internal/treelifecycle/lifecycle.go ReserveCleanup treelock.RequireTrees(treelock.RequireTrees)
`
