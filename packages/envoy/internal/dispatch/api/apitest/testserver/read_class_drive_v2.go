//go:build testhooks

package testserver

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

const DriveMilestoneID = "first-eval"

type driveCopy struct {
	From   string
	Target string
	Change func(drive *apitest.RowDrive)
}

var readDriveCopies, getWriteDriveCopies apitest.ModuleRows[driveCopy]

func init() {
	apitest.AddRows(ReadRowDrives, "ReadRowDrives", copiedDrives(ReadRowDrives, &readDriveCopies))
	apitest.AddRows(apitest.GetWriteDrives, "GetWriteDrives", copiedDrives(apitest.GetWriteDrives, &getWriteDriveCopies))
}

func copiedDrives(rows map[string]apitest.RowDrive, copies *apitest.ModuleRows[driveCopy]) map[string]apitest.RowDrive {
	copied := map[string]apitest.RowDrive{}
	for route, made := range copies.All() {
		drive, held := rows[made.From]
		if !held {
			panic(fmt.Sprintf("the drive of %s is a copy of the drive of %s, which has none", route, made.From))
		}
		drive.Target = cmp.Or(made.Target, strings.Replace(drive.Target, "/api/v1", "/api/v2", 1))
		if made.Change != nil {
			drive.Volatile = slices.Clone(drive.Volatile)
			made.Change(&drive)
		}
		copied[route] = drive
	}
	return copied
}
