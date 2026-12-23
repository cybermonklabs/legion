//go:build !legion_worker

package main

import (
	"slices"
	"strconv"
	"strings"
)

const ghRunWatchFloor = 60

var ghRunWatchNotice = "legion gh: run watch polls at most once every " + strconv.Itoa(ghRunWatchFloor) +
	" seconds, to spare the GitHub App's hourly API limit"

func ghRunWatchArgs(args []string) ([]string, bool) {
	interval := int64(3)
	end := len(args)
	for i := 0; i < end; i++ {
		arg := args[i]
		var value string
		switch {
		case arg == "--":
			end = i
			continue
		case arg == "--interval" || arg == "-i":
			i++
			if i == end {
				return args, false
			}
			value = args[i]
		case strings.HasPrefix(arg, "--interval="):
			value = strings.TrimPrefix(arg, "--interval=")
		case strings.HasPrefix(arg, "-i"):
			value = strings.TrimPrefix(strings.TrimPrefix(arg, "-i"), "=")
		default:
			continue
		}
		parsed, err := strconv.ParseInt(value, 0, 64)
		if err != nil {
			return args, false
		}
		interval = parsed
	}
	if interval >= ghRunWatchFloor {
		return args, false
	}
	return slices.Insert(args, end, "--interval", strconv.Itoa(ghRunWatchFloor)), true
}
