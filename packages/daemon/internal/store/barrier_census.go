package store

const barrierCensus = `
internal/store/idle.go Store.ReleaseIdleIssue TransactScoped(treelock.Exclusive())
internal/store/idle.go Store.declinePodDelete TransactScoped(treelock.Exclusive())
internal/store/idle.go releaseIdleIssueTx treelock.Ensure(treelock.Ensure)
internal/store/issue_suspend.go Store.IssueSuspension ReadScoped(treelock.Exclusive())
internal/store/pause.go Store.Pause TransactScoped(treelock.Exclusive())
internal/store/project_release.go Store.StartProjectRelease TransactScoped(treelock.Exclusive())
internal/store/retired_outbox.go Store.RetireMergeForwardAtBoot TransactScoped(treelock.Exclusive())
internal/store/tree_lifecycle.go Store.AdmitClaim TransactScoped(treelock.Exclusive())
internal/store/tree_lifecycle.go Store.CheckLaunch TransactScoped(treelock.Exclusive())
internal/store/tree_lifecycle.go Store.CleanupReservedTree TransactScoped(treelock.Exclusive())
internal/store/tree_lifecycle.go Store.ReopenTreeForRetro TransactScoped(treelock.Exclusive())
internal/store/tree_lifecycle.go Store.ReserveOperatorTreeCleanup TransactScoped(treelock.Exclusive())
internal/store/tree_lifecycle.go Store.ReserveWorkflowTreeCleanup TransactScoped(treelock.Exclusive())
internal/store/tree_lifecycle.go Store.openTreeLifecycle TransactScoped(treelock.Exclusive())
internal/store/workspace_no_reader_notice.go ReopenNoReaderNoticeTx treelock.Ensure(treelock.Ensure)
internal/store/workspace_release.go EndNoReaderNoticeTx treelock.Ensure(treelock.Ensure)
internal/store/workspace_release.go Store.ConfirmPodRelease TransactScoped(treelock.Exclusive())
internal/store/workspace_release.go Store.PodReleaseConfirmationNow ReadScoped(treelock.Exclusive())
internal/store/workspace_release.go Store.UsePodReleaseConfirmation TransactScoped(treelock.Exclusive())
`
