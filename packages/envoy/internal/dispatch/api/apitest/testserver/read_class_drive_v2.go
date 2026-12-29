//go:build testhooks

package testserver

import (
	"cmp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

// driveCopy is the drive of a read that answers as another does: From names that read. An empty
// Target is From's under /api/v2, and Change is what else differs.
type driveCopy struct {
	From   string
	Target string
	Change func(drive *apitest.RowDrive)
}

var (
	readDriveCopies     = map[string]driveCopy{}
	getWriteDriveCopies = map[string]driveCopy{}
)

// The copies wait for init because a module's file can add a copy before another adds its From.
func init() {
	apitest.AddRows(ReadRowDrives, "ReadRowDrives", copiedDrives(ReadRowDrives, readDriveCopies))
	apitest.AddRows(apitest.GetWriteDrives, "GetWriteDrives", copiedDrives(apitest.GetWriteDrives, getWriteDriveCopies))
}

func copiedDrives(rows map[string]apitest.RowDrive, copies map[string]driveCopy) map[string]apitest.RowDrive {
	copied := make(map[string]apitest.RowDrive, len(copies))
	for route, made := range copies {
		drive := rows[made.From]
		drive.Target = cmp.Or(made.Target, strings.Replace(drive.Target, "/api/v1", "/api/v2", 1))
		if made.Change != nil {
			drive.Volatile = slices.Clone(drive.Volatile)
			made.Change(&drive)
		}
		copied[route] = drive
	}
	return copied
}
