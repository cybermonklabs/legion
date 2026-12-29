package sockettest

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

func Descriptors(pid int, inode uint64) ([]int, error) {
	dir := filepath.Join("/proc", strconv.Itoa(pid), "fd")
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	link := fmt.Sprintf("socket:[%d]", inode)
	var descriptors []int
	for _, entry := range entries {
		target, err := os.Readlink(filepath.Join(dir, entry.Name()))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if target != link {
			continue
		}
		descriptor, err := strconv.Atoi(entry.Name())
		if err != nil {
			return nil, fmt.Errorf("%s lists %q, which is no descriptor", dir, entry.Name())
		}
		descriptors = append(descriptors, descriptor)
	}
	slices.Sort(descriptors)
	return descriptors, nil
}

type Row struct {
	Local string
	State string
	Inode uint64
}

func TCPRows() ([]Row, error) {
	var rows []Row
	for _, table := range []string{"tcp", "tcp6"} {
		path := filepath.Join("/proc", "net", table)
		data, err := os.ReadFile(path)
		if table == "tcp6" && errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		_, body, _ := strings.Cut(string(data), "\n")
		for line := range strings.SplitSeq(body, "\n") {
			fields := strings.Fields(line)
			if len(fields) < 10 {
				continue
			}
			inode, err := strconv.ParseUint(fields[9], 10, 64)
			if err != nil {
				return nil, fmt.Errorf("%s has a row whose inode is %q: %s", path, fields[9], line)
			}
			rows = append(rows, Row{Local: fields[1], State: fields[3], Inode: inode})
		}
	}
	return rows, nil
}
