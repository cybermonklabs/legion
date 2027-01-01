package builder

import (
	"errors"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

type diskProcess struct {
	pid    int
	parent int
	start  uint64
}

type diskInode struct {
	device uint64
	inode  uint64
}

type diskDirectory struct {
	inode    diskInode
	changed  unix.Timespec
	modified unix.Timespec
}

type diskFile struct {
	inode       diskInode
	blocks      int64
	changed     unix.Timespec
	target      string
	directories []diskDirectory
}

type diskDescriptor struct {
	path string
	file diskFile
}

type diskProcessFiles struct {
	process diskProcess
	files   []diskDescriptor
}

func readDiskProcess(pid int) (diskProcess, error) {
	fields, err := readDiskTaskStat(filepath.Join("/proc", strconv.Itoa(pid)))
	if err != nil {
		return diskProcess{}, err
	}
	parent, parentErr := strconv.Atoi(fields[1])
	start, startErr := strconv.ParseUint(fields[19], 10, 64)
	return diskProcess{pid: pid, parent: parent, start: start}, errors.Join(parentErr, startErr)
}

func readDiskTaskStat(task string) ([]string, error) {
	body, err := os.ReadFile(filepath.Join(task, "stat"))
	if err != nil {
		return nil, err
	}
	text := string(body)
	end := strings.LastIndexByte(text, ')')
	if end < 0 {
		return nil, errors.New("invalid process stat")
	}
	fields := strings.Fields(text[end+1:])
	if len(fields) < 20 {
		return nil, errors.New("incomplete process stat")
	}
	return fields, nil
}

type diskProcessTable struct {
	root int
	pids []int
}

func liveDiskProcessTable() (diskProcessTable, error) {
	self, err := os.Readlink("/proc/self")
	if err != nil {
		return diskProcessTable{}, err
	}
	root, err := strconv.Atoi(self)
	if err != nil {
		return diskProcessTable{}, err
	}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return diskProcessTable{}, err
	}
	table := diskProcessTable{root: root}
	for _, entry := range entries {
		if pid, err := strconv.Atoi(entry.Name()); err == nil {
			table.pids = append(table.pids, pid)
		}
	}
	return table, nil
}

func openDiskAllocation(scratch string) (int64, bool) {
	table, err := liveDiskProcessTable()
	if err != nil {
		return 0, false
	}
	return table.openAllocation(scratch)
}

func (table diskProcessTable) openAllocation(scratch string) (int64, bool) {
	if scratch == "" || table.root <= 0 {
		return 0, false
	}
	prefix := strings.TrimRight(scratch, string(filepath.Separator)) + string(filepath.Separator)
	root, err := readDiskProcess(table.root)
	if err != nil {
		return 0, false
	}
	var incomplete bool
	processes := map[int]diskProcess{root.pid: root}
	children := make(map[int][]diskProcess)
	for _, pid := range table.pids {
		if pid <= 0 || pid == root.pid {
			continue
		}
		process, err := readDiskProcess(pid)
		if err != nil {
			incomplete = incomplete || diskReadUnavailable(err)
			continue
		}
		processes[pid] = process
		children[process.parent] = append(children[process.parent], process)
	}

	var observations []diskProcessFiles
	queue := []diskProcess{root}
	for len(queue) > 0 {
		process := queue[0]
		queue = queue[1:]
		files, partial := process.openFiles(prefix)
		incomplete = incomplete || partial
		if len(files) > 0 {
			observations = append(observations, diskProcessFiles{process: process, files: files})
		}
		for _, child := range children[process.pid] {
			if child.start >= process.start {
				queue = append(queue, child)
			}
		}
	}

	var total int64
	seen := make(map[diskInode]bool)
	for _, observation := range observations {
		var retained []diskFile
		for _, descriptor := range observation.files {
			if seen[descriptor.file.inode] {
				continue
			}
			current, err := inspectDiskFile(descriptor.path, prefix)
			incomplete = incomplete || diskReadUnavailable(err)
			previous := descriptor.file
			if err == nil && current.inode == previous.inode && current.blocks == previous.blocks &&
				current.changed == previous.changed && current.target == previous.target &&
				slices.Equal(current.directories, previous.directories) {
				retained = append(retained, current)
			}
		}
		current, err := diskAncestryIsCurrent(root, observation.process, processes)
		incomplete = incomplete || diskReadUnavailable(err)
		if !current {
			continue
		}
		for _, file := range retained {
			if seen[file.inode] {
				continue
			}
			if file.blocks > (math.MaxInt64-total)/512 {
				return 0, false
			}
			total += file.blocks * 512
			seen[file.inode] = true
		}
	}
	return total, total > 0 || !incomplete
}

func diskAncestryIsCurrent(root, process diskProcess, processes map[int]diskProcess) (bool, error) {
	for range len(processes) {
		current, err := readDiskProcess(process.pid)
		if err != nil || current != process {
			return false, err
		}
		if process == root {
			return true, nil
		}
		parent, ok := processes[process.parent]
		if !ok || parent.start > process.start {
			return false, nil
		}
		process = parent
	}
	return false, nil
}

func diskReadUnavailable(err error) bool {
	return err != nil && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, unix.ESRCH) && !errors.Is(err, unix.EBADF)
}

var readDiskDescriptorDirectory = os.ReadDir

func (process diskProcess) openFiles(prefix string) ([]diskDescriptor, bool) {
	leader := filepath.Join("/proc", strconv.Itoa(process.pid))
	files, listed, incomplete := diskTaskFiles(leader, prefix)
	if listed {
		return files, incomplete
	}
	threads, err := os.ReadDir(filepath.Join(leader, "task"))
	if err != nil {
		return nil, incomplete || diskReadUnavailable(err)
	}
	for _, thread := range threads {
		if thread.Name() == strconv.Itoa(process.pid) {
			continue
		}
		more, _, partial := diskTaskFiles(filepath.Join(leader, "task", thread.Name()), prefix)
		files = append(files, more...)
		incomplete = incomplete || partial
	}
	return files, incomplete
}

func diskTaskFiles(task, prefix string) ([]diskDescriptor, bool, bool) {
	directory := filepath.Join(task, "fd")
	entries, err := readDiskDescriptorDirectory(directory)
	if err != nil {
		return nil, false, !diskTaskExited(task, err)
	}
	var files []diskDescriptor
	var incomplete bool
	for _, entry := range entries {
		path := filepath.Join(directory, entry.Name())
		file, err := inspectDiskFile(path, prefix)
		incomplete = incomplete || diskReadUnavailable(err)
		if file.blocks > 0 {
			files = append(files, diskDescriptor{path: path, file: file})
		}
	}
	return files, len(entries) > 0, incomplete
}

func diskTaskExited(task string, readErr error) bool {
	if !diskReadUnavailable(readErr) {
		return true
	}
	fields, err := readDiskTaskStat(task)
	if err != nil {
		return !diskReadUnavailable(err)
	}
	return fields[0] == "Z" || fields[0] == "X"
}

func inspectDiskFile(path, prefix string) (diskFile, error) {
	target, err := os.Readlink(path)
	if err != nil || !strings.HasPrefix(target, prefix) {
		return diskFile{}, err
	}
	fd, err := unix.Open(path, unix.O_PATH|unix.O_CLOEXEC, 0)
	if err != nil {
		return diskFile{}, err
	}
	defer unix.Close(fd)
	resolved := filepath.Join("/proc/self/fd", strconv.Itoa(fd))
	target, err = os.Readlink(resolved)
	if err != nil || !strings.HasPrefix(target, prefix) {
		return diskFile{}, err
	}
	var info unix.Stat_t
	if err := unix.Fstat(fd, &info); err != nil || info.Mode&unix.S_IFMT != unix.S_IFREG || info.Blocks <= 0 {
		return diskFile{}, err
	}
	directories, err := diskDirectories(target, filepath.Clean(prefix))
	if err != nil {
		return diskFile{}, err
	}
	if current, err := os.Readlink(resolved); err != nil || current != target {
		return diskFile{}, err
	}
	return diskFile{inode: diskInode{device: info.Dev, inode: info.Ino}, blocks: info.Blocks,
		changed: info.Ctim, target: target, directories: directories}, nil
}

func diskDirectories(target, scratch string) ([]diskDirectory, error) {
	var result []diskDirectory
	for dir := filepath.Dir(target); ; dir = filepath.Dir(dir) {
		var info unix.Stat_t
		if err := unix.Lstat(dir, &info); err != nil {
			return nil, err
		}
		if info.Mode&unix.S_IFMT != unix.S_IFDIR {
			return nil, unix.ENOTDIR
		}
		result = append(result, diskDirectory{inode: diskInode{device: info.Dev, inode: info.Ino},
			changed: info.Ctim, modified: info.Mtim})
		if dir == scratch {
			return result, nil
		}
		if dir == filepath.Dir(dir) {
			return nil, unix.EINVAL
		}
	}
}
