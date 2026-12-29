package daemon

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

func rigChildRunning(pid int, path string) int {
	want, err := filepath.Abs(path)
	if err == nil {
		want, err = filepath.EvalSymlinks(want)
	}
	if err != nil {
		return 0
	}
	children, listed := rigListedChildren(pid)
	if !listed {
		children = rigChildrenByParent(pid)
	}
	for _, child := range children {
		if exe, err := os.Readlink(filepath.Join("/proc", strconv.Itoa(child), "exe")); err == nil && exe == want {
			return child
		}
	}
	return 0
}

func rigListedChildren(pid int) (children []int, listed bool) {
	lists, _ := filepath.Glob(filepath.Join("/proc", strconv.Itoa(pid), "task", "*", "children"))
	for _, list := range lists {
		body, err := os.ReadFile(list)
		if err != nil {
			continue
		}
		for _, field := range strings.Fields(string(body)) {
			if child, err := strconv.Atoi(field); err == nil {
				children = append(children, child)
			}
		}
	}
	return children, len(lists) > 0
}

func rigChildrenByParent(pid int) []int {
	entries, _ := os.ReadDir("/proc")
	var children []int
	for _, entry := range entries {
		child, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		if status, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "status")); err == nil && parentOf(string(status)) == pid {
			children = append(children, child)
		}
	}
	return children
}

func parentOf(status string) int {
	for _, line := range strings.Split(status, "\n") {
		rest, found := strings.CutPrefix(line, "PPid:")
		if !found {
			continue
		}
		parent, err := strconv.Atoi(strings.TrimSpace(rest))
		if err != nil {
			return 0
		}
		return parent
	}
	return 0
}
