package memoryguard

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"

	"github.com/cybermonklabs/legion/packages/daemon/internal/fault"
)

type GroupReader struct {
	proc    string
	stat    []byte
	smaps   []byte
	mapped  map[memfdID]bool
	members []int
	meminfo heldFile
}

func NewGroupReader(proc string) *GroupReader {
	return &GroupReader{
		proc:    proc,
		stat:    make([]byte, 0, 512),
		mapped:  map[memfdID]bool{},
		meminfo: heldFile{path: filepath.Join(proc, "meminfo")},
	}
}

func (r *GroupReader) Read(pgid int) (size uint64, processes int, err error) {
	dir, err := os.Open(r.proc)
	if err != nil {
		return 0, 0, err
	}
	names, err := dir.Readdirnames(-1)
	_ = dir.Close()
	if err != nil {
		return 0, 0, err
	}
	clear(r.mapped)
	r.members = r.members[:0]
	for _, name := range fault.ProcNames(names) {
		pid, err := strconv.Atoi(name)
		if err != nil || pid <= 0 {
			continue
		}
		at := filepath.Join(r.proc, name)
		stat, err := readAll(filepath.Join(at, "stat"), r.stat)
		r.stat = stat
		if err != nil {
			continue
		}
		state, group, ok := statGroup(stat)
		if !ok || group != pgid || exited(at, state) {
			continue
		}
		smaps, err := readAll(filepath.Join(at, "smaps"), r.smaps)
		r.smaps = smaps
		if err != nil {
			continue
		}
		size += smapsSize(smaps, r.mapped)
		r.members = append(r.members, pid)
	}
	var shmem uint64
	if data, err := r.meminfo.read(); err == nil {
		shmem, _ = meminfoBytes(data, "Shmem")
	}
	for _, pid := range r.members {
		size += heldMemfdBytes(filepath.Join(r.proc, strconv.Itoa(pid)), memfdPrefix, r.mapped, shmem)
	}
	return size, len(r.members), nil
}

func (r *GroupReader) Close() { r.meminfo.close() }

func statGroup(stat []byte) (state byte, pgrp int, ok bool) {
	end := bytes.LastIndexByte(stat, ')')
	if end < 0 {
		return 0, 0, false
	}
	rest := stat[end+1:]
	var fields [3][]byte
	for i := range fields {
		rest = bytes.TrimLeft(rest, " ")
		fields[i], rest, _ = bytes.Cut(rest, []byte{' '})
	}
	n, after, ok := parseUint(fields[2])
	if !ok || len(after) != 0 || len(fields[0]) != 1 || n > uint64(^uint32(0)>>1) {
		return 0, 0, false
	}
	return fields[0][0], int(n), true
}
