package memoryguard

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
)

func SelfMemoryHeadroom() (uint64, bool) {
	return processMemoryHeadroom("/proc")
}

func processMemoryHeadroom(proc string) (uint64, bool) {
	memberships, mounts, err := readMemoryCgroupMounts(proc)
	if err != nil || len(memberships) == 0 {
		return 0, false
	}
	member := memberships[0]
	if !filepath.IsAbs(member.path) || filepath.Clean(member.path) != member.path {
		return 0, false
	}

	var selected mount
	var dir string
	for _, m := range mounts {
		if !m.hasMemoryController(member.version) || !filepath.IsAbs(m.root) || filepath.Clean(m.root) != m.root ||
			!filepath.IsAbs(m.point) || filepath.Clean(m.point) != m.point {
			continue
		}
		if candidate, ok := m.cgroupDir(member.path); ok && (dir == "" || len(m.root) < len(selected.root)) {
			selected, dir = m, candidate
		}
	}
	if dir == "" {
		return 0, false
	}

	var tightest figure
	for {
		atMount := dir == selected.point
		unifiedRoot := atMount && member.version == cgroupV2 && selected.root == "/"
		headroom, verified := cgroupHeadroom(newCgroupFiles(member.version, dir), unifiedRoot)
		if !verified {
			return 0, false
		}
		if headroom.ok && (!tightest.ok || headroom.n < tightest.n) {
			tightest = headroom
		}
		if atMount {
			return tightest.n, tightest.ok
		}
		dir = filepath.Dir(dir)
	}
}

func cgroupHeadroom(files cgroupFiles, unifiedRoot bool) (figure, bool) {
	defer files.close()
	data, err := files.limit.read()
	if err != nil {
		if unifiedRoot && errors.Is(err, os.ErrNotExist) {
			_, err := files.usage.read()
			return figure{}, errors.Is(err, os.ErrNotExist)
		}
		return figure{}, false
	}
	if files.version == cgroupV2 && bytes.Equal(bytes.TrimSpace(data), []byte("max")) {
		return figure{}, true
	}
	limit, ok := parseCount(data)
	if !ok {
		return figure{}, false
	}
	if files.version == cgroupV1 && limit >= noLimit {
		return figure{}, true
	}
	usage := files.readUsage()
	if !usage.ok {
		return figure{}, false
	}
	return figure{n: limit - min(limit, usage.n), ok: true}, true
}
