package platform

import "github.com/cybermonklabs/legion/packages/envoy/oplimit"

var _ = oplimit.Declare(
	oplimit.Duration("IndexBuildOverdueAfter", IndexBuildOverdueAfter, "Default age, read on the database's clock, past which an owed index build is overdue: every Dispatch process writes dispatch: an index build is overdue for it at each read of its overdue check, from its own owed set or from the declarations of every build. The deployment's overdue alert selects that line."),
	oplimit.Duration("IndexBuildOverdueEvery", IndexBuildOverdueEvery, "Default interval between two reads of the owed index builds by the overdue check every Dispatch process runs, so each process writes the overdue line once an interval for each overdue index. The overdue alert's auto-close is longer, so an index still owed keeps its alert open."),
)
