package api

import (
	"maps"
	"slices"
	"strings"
)

// driveCopy is the drive of a /api/v2 read that answers for a /api/v1 read whose drive asserts
// what the /api/v2 read runs too: that drive, keyed from, sent at target, or where target is
// empty at the /api/v1 drive's own target under /api/v2; change, where set, changes the copy. A
// read whose path or query keys differ names its own target.
type driveCopy struct {
	from   string
	target string
	change func(*rowDrive)
}

// readRowDriveCopies and getWriteDriveCopies are the copies the module files add, which init
// makes drives of.
var (
	readRowDriveCopies  = map[string]driveCopy{}
	getWriteDriveCopies = map[string]driveCopy{}
)

// AddReadRowDriveCopies adds copies to readRowDrives, each from the module file of its route
// (addToMap).
func AddReadRowDriveCopies(entries map[string]driveCopy) struct{} {
	return addToMap("readRowDrives", readRowDriveCopies, entries, servedAsKeyed)
}

// AddGetWriteDriveCopies adds copies to getWriteDrives, each from the module file of its route
// (addToMap).
func AddGetWriteDriveCopies(entries map[string]driveCopy) struct{} {
	return addToMap("getWriteDrives", getWriteDriveCopies, entries, servedAsKeyed)
}

// The module files add their drives and copies as the package's variables initialize, and an init
// function runs after every one of them, so each copy finds the drive it copies whatever file adds
// that drive.
func init() {
	copyDrives(readRowDrives, readRowDriveCopies)
	copyDrives(getWriteDrives, getWriteDriveCopies)
}

// copyDrives adds each copy of copies to drives.
func copyDrives(drives map[string]rowDrive, copies map[string]driveCopy) {
	for _, route := range slices.Sorted(maps.Keys(copies)) {
		copied := copies[route]
		drive, held := drives[copied.from]
		if !held {
			panic(route + " copies the drive of " + copied.from + ", which no module file adds")
		}
		if _, held := drives[route]; held {
			panic(route + " is added as a drive and as a copy")
		}
		if copied.target == "" {
			drive.target = strings.Replace(drive.target, "/api/v1", "/api/v2", 1)
		} else {
			drive.target = copied.target
		}
		if copied.change != nil {
			copied.change(&drive)
		}
		drives[route] = drive
	}
}

// driveAtBothVersions is the drives of a row one declaration serves at both versions, which takes
// the same drive at each mount: target, and a statement sql matches, under each version's path.
func driveAtBothVersions(pattern, target, sql string) map[string]rowDrive {
	drives := map[string]rowDrive{}
	for _, version := range []string{"/api/v1", "/api/v2"} {
		drives["GET "+version+pattern] = rowDrive{target: version + target, statement: statementOf(sql)}
	}
	return drives
}
