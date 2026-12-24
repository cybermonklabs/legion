package api

import (
	"maps"
	"slices"
	"strings"
)

type driveCopy struct {
	from   string
	target string
	change func(*rowDrive)
}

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

func init() {
	copyDrives(readRowDrives, readRowDriveCopies)
	copyDrives(getWriteDrives, getWriteDriveCopies)
}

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

func driveAtBothVersions(pattern, target, sql string) map[string]rowDrive {
	drives := map[string]rowDrive{}
	for _, version := range []string{"/api/v1", "/api/v2"} {
		drives["GET "+version+pattern] = rowDrive{target: version + target, statement: statementOf(sql)}
	}
	return drives
}
