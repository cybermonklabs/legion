package memoryguard

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

const (
	cgroupV1 = "v1"
	cgroupV2 = "v2"
)

type cgroupFiles struct {
	version string
	dir     string
	kills   heldFile
	usage   heldFile
	limit   heldFile
	stat    heldFile
	keys    statKeys
}

type statKeys struct{ anon, file, inactiveFile, shmem string }

var (
	v2StatKeys = statKeys{anon: "anon", file: "file", inactiveFile: "inactive_file", shmem: "shmem"}
	v1StatKeys = statKeys{anon: "total_rss", file: "total_cache", inactiveFile: "total_inactive_file", shmem: "total_shmem"}
)

func newCgroupFiles(version, dir string) cgroupFiles {
	held := func(name string) heldFile { return heldFile{path: filepath.Join(dir, name)} }
	switch version {
	case cgroupV2:
		return cgroupFiles{version: version, dir: dir, kills: held("memory.events"), usage: held("memory.current"),
			limit: held("memory.max"), stat: held("memory.stat"), keys: v2StatKeys}
	case cgroupV1:
		return cgroupFiles{version: version, dir: dir, kills: held("memory.oom_control"), usage: held("memory.usage_in_bytes"),
			limit: held("memory.limit_in_bytes"), stat: held("memory.stat"), keys: v1StatKeys}
	}
	return cgroupFiles{}
}

type figure struct {
	n  uint64
	ok bool
}

func (f figure) String() string {
	if !f.ok {
		return "-"
	}
	return strconv.FormatUint(f.n, 10)
}

type cgroupStat struct {
	anon, file, inactiveFile, shmem figure
}

func (c *cgroupFiles) readKills() (uint64, error) {
	if c.version == "" {
		return 0, errors.New("no memory cgroup")
	}
	data, err := c.kills.read()
	if err != nil {
		return 0, err
	}
	n, ok := keyedCount(data, "oom_kill")
	if !ok {
		return 0, fmt.Errorf("%s has no oom_kill line", c.kills.path)
	}
	return n, nil
}

func (c *cgroupFiles) readUsage() figure {
	if c.version == "" {
		return figure{}
	}
	data, err := c.usage.read()
	if err != nil {
		return figure{}
	}
	n, ok := parseCount(data)
	return figure{n: n, ok: ok}
}

func (c *cgroupFiles) readLimit() figure {
	if c.version == "" {
		return figure{}
	}
	data, err := c.limit.read()
	if err != nil {
		return figure{}
	}
	n, ok := parseCount(data)
	return figure{n: n, ok: ok && n > 0 && n < noLimit}
}

func (c *cgroupFiles) readStat() cgroupStat {
	if c.version == "" {
		return cgroupStat{}
	}
	data, err := c.stat.read()
	if err != nil {
		return cgroupStat{}
	}
	read := func(key string) figure {
		n, ok := keyedCount(data, key)
		return figure{n: n, ok: ok}
	}
	return cgroupStat{anon: read(c.keys.anon), file: read(c.keys.file), inactiveFile: read(c.keys.inactiveFile), shmem: read(c.keys.shmem)}
}

func (c *cgroupFiles) oomGroup() figure {
	if c.version != cgroupV2 {
		return figure{}
	}
	data, err := os.ReadFile(filepath.Join(c.dir, "memory.oom.group"))
	if err != nil {
		return figure{}
	}
	n, ok := parseCount(data)
	return figure{n: n, ok: ok}
}

func (c *cgroupFiles) close() {
	c.kills.close()
	c.usage.close()
	c.limit.close()
	c.stat.close()
}

func keyedCount(data []byte, key string) (uint64, bool) {
	for len(data) > 0 {
		var line []byte
		line, data, _ = bytes.Cut(data, []byte{'\n'})
		if len(line) > len(key) && line[len(key)] == ' ' && string(line[:len(key)]) == key {
			return parseCount(line[len(key)+1:])
		}
	}
	return 0, false
}

func cgroupVersionOf(dir string) string {
	has := func(name string) bool {
		_, err := os.Stat(filepath.Join(dir, name))
		return err == nil
	}
	switch {
	case has("memory.current") || has("memory.events"):
		return cgroupV2
	case has("memory.usage_in_bytes") || has("memory.oom_control"):
		return cgroupV1
	}
	return ""
}

func findCgroup(proc string) (version, dir string, err error) {
	memberships, mounts, err := readMemoryCgroupMounts(proc)
	if err != nil {
		return "", "", err
	}
	for _, member := range memberships {
		for _, m := range mounts {
			if m.hasMemoryController(member.version) {
				probe := newCgroupFiles(member.version, "").usage.path
				return member.version, m.dirOf(member.path, probe), nil
			}
		}
	}
	return "", "", fmt.Errorf("no mounted memory cgroup holds this process by %s and %s",
		filepath.Join(proc, "self", "cgroup"), filepath.Join(proc, "self", "mountinfo"))
}

type cgroupMembership struct {
	version string
	path    string
}

func readMemoryCgroupMounts(proc string) ([]cgroupMembership, []mount, error) {
	membership, err := os.ReadFile(filepath.Join(proc, "self", "cgroup"))
	if err != nil {
		return nil, nil, err
	}
	table, err := os.ReadFile(filepath.Join(proc, "self", "mountinfo"))
	if err != nil {
		return nil, nil, err
	}
	var v1Path, v2Path string
	var inV1, inV2 bool
	for line := range strings.SplitSeq(string(membership), "\n") {
		id, rest, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		controllers, path, ok := strings.Cut(rest, ":")
		switch {
		case !ok:
		case id == "0" && controllers == "":
			v2Path, inV2 = path, true
		case slices.Contains(strings.Split(controllers, ","), "memory"):
			v1Path, inV1 = path, true
		}
	}
	var memberships []cgroupMembership
	if inV1 {
		memberships = append(memberships, cgroupMembership{version: cgroupV1, path: v1Path})
	}
	if inV2 {
		memberships = append(memberships, cgroupMembership{version: cgroupV2, path: v2Path})
	}
	return memberships, parseMountinfo(table), nil
}

type mount struct {
	root, point, fstype, superOptions string
}

func (m mount) hasMemoryController(version string) bool {
	switch version {
	case cgroupV1:
		return m.fstype == "cgroup" && slices.Contains(strings.Split(m.superOptions, ","), "memory")
	case cgroupV2:
		return m.fstype == "cgroup2"
	}
	return false
}

func parseMountinfo(table []byte) []mount {
	var mounts []mount
	for line := range strings.SplitSeq(string(table), "\n") {
		before, after, ok := strings.Cut(line, " - ")
		if !ok {
			continue
		}
		fields, rest := strings.Fields(before), strings.Fields(after)
		if len(fields) < 5 || len(rest) < 3 {
			continue
		}
		mounts = append(mounts, mount{root: unescapeMount(fields[3]), point: unescapeMount(fields[4]), fstype: rest[0], superOptions: rest[2]})
	}
	return mounts
}

func (m mount) dirOf(path, probe string) string {
	dir, ok := m.cgroupDir(path)
	if !ok {
		dir = m.point
	}
	if _, err := os.Stat(filepath.Join(dir, probe)); err != nil {
		if _, err := os.Stat(filepath.Join(m.point, probe)); err == nil {
			return m.point
		}
	}
	return dir
}

func (m mount) cgroupDir(path string) (string, bool) {
	rel, ok := strings.CutPrefix(path, m.root)
	if !ok || (m.root != "/" && rel != "" && !strings.HasPrefix(rel, "/")) {
		return "", false
	}
	return filepath.Join(m.point, rel), true
}

func unescapeMount(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) {
			if n, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(n))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}
