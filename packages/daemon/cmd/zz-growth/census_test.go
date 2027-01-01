//go:build cgo

package main

import (
	"bytes"
	"cmp"
	"fmt"
	"runtime"
	"runtime/pprof"
	"slices"
	"strconv"
	"strings"
	"unsafe"
)

// censusFlow prints what the flow holds once the scan is done: the live heap after a collection,
// the memo's entries with the bytes of its distinct strings, widen's chain states, the reads of
// each node, the results of bound calls, and the heap profile grouped by the first frame of the
// check (HEAPTOP) and by the first two (HEAP2TOP).
func censusFlow(flow *goFlow) {
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	fmt.Printf("CENSUS live heap=%dMiB sys=%dMiB objects=%d\n", m.HeapAlloc>>20, m.Sys>>20, m.HeapObjects)

	entries, byKind, byWhat := 0, map[originKind]int{}, map[uint8]int{}
	strs := map[*byte]struct{}{}
	textBytes, allTextBytes, nodes := 0, 0, 0
	for key, set := range flow.memo {
		entries += len(set)
		byWhat[key.what] += len(set)
		for o := range set {
			byKind[o.kind]++
			if o.node != nil {
				nodes++
			}
			if len(o.text) == 0 {
				continue
			}
			allTextBytes += len(o.text)
			p := unsafe.StringData(o.text)
			if _, ok := strs[p]; !ok {
				strs[p] = struct{}{}
				textBytes += len(o.text)
			}
		}
	}
	fmt.Printf("CENSUS memo nodes=%d entries=%d withNode=%d byKind=%v byWhat=%v uniqueStrings=%d uniqueStringMiB=%d summedStringMiB=%d\n",
		len(flow.memo), entries, nodes, byKind, byWhat, len(strs), textBytes>>20, allTextBytes>>20)
	strs = nil

	depth, ended, lengths, chainBytes, mixedBytes := 0, 0, 0, 0, 0
	for _, c := range flow.chains {
		depth += len(c.depth)
		ended += len(c.ended)
		for _, l := range c.lengths {
			lengths += len(l)
		}
		for v := range c.depth {
			chainBytes += len(v.text)
			if v.kind != textOrigin {
				mixedBytes += len(v.text)
			}
		}
	}
	fmt.Printf("CENSUS chains nodes=%d depth=%d ended=%d lengths=%d chainTextMiB=%d notTextChainMiB=%d\n",
		len(flow.chains), depth, ended, lengths, chainBytes>>20, mixedBytes>>20)

	reads, maxReads := 0, 0
	for _, r := range flow.reads {
		reads += len(r.nodes)
		maxReads = max(maxReads, len(r.nodes))
	}
	sinkReads := 0
	for _, s := range flow.sinks {
		sinkReads += len(s.reads)
	}
	fmt.Printf("CENSUS reads nodes=%d entries=%d max=%d sinkReads=%d grownAt=%d computes=%d round=%d growing=%d frozen=%d targets=%d\n",
		len(flow.reads), reads, maxReads, sinkReads, len(flow.grownAt), len(flow.computes), len(flow.round), len(flow.growing), len(flow.frozen), len(flow.targets))

	boundVals, boundReads, boundKeyBytes := 0, 0, 0
	for k, b := range flow.bound {
		boundVals += len(b.values)
		boundReads += len(b.reads.nodes)
		boundKeyBytes += len(k)
	}
	storedBy := 0
	for _, w := range flow.storedBy {
		storedBy += len(w)
	}
	fmt.Printf("CENSUS bound keys=%d values=%d reads=%d keyMiB=%d ids=%d storedBy=%d/%d writes=%d escaping=%d\n",
		len(flow.bound), boundVals, boundReads, boundKeyBytes>>20, len(flow.ids), len(flow.storedBy), storedBy, len(flow.writes), len(flow.escaping))

	var buf bytes.Buffer
	if err := pprof.Lookup("heap").WriteTo(&buf, 1); err != nil {
		fmt.Printf("PROFERR %v\n", err)
		return
	}
	one, two := map[string]int64{}, map[string]int64{}
	var inuse int64
	var frames []string
	flush := func() {
		if inuse == 0 || len(frames) == 0 {
			return
		}
		one[frames[0]] += inuse
		key := frames[0]
		if len(frames) > 1 {
			key += " <- " + frames[1]
		}
		two[key] += inuse
	}
	for _, line := range strings.Split(buf.String(), "\n") {
		switch {
		case line != "" && line[0] >= '0' && line[0] <= '9':
			flush()
			inuse, frames = 0, nil
			fields := strings.Fields(line)
			if len(fields) > 1 {
				inuse, _ = strconv.ParseInt(fields[1], 10, 64)
			}
		case strings.HasPrefix(line, "#\t"):
			fields := strings.Fields(line)
			if len(fields) < 4 || !strings.HasPrefix(fields[2], "main.") {
				continue
			}
			file := fields[3]
			if i := strings.LastIndex(file, "/"); i >= 0 {
				file = file[i+1:]
			}
			frames = append(frames, fields[2]+" "+file)
		}
	}
	flush()
	for _, table := range []struct {
		name string
		m    map[string]int64
	}{{"HEAPTOP", one}, {"HEAP2TOP", two}} {
		keys := make([]string, 0, len(table.m))
		var total int64
		for k, v := range table.m {
			keys = append(keys, k)
			total += v
		}
		slices.SortFunc(keys, func(a, b string) int { return cmp.Compare(table.m[b], table.m[a]) })
		fmt.Printf("%s total=%dMiB\n", table.name, total>>20)
		for i, k := range keys {
			if i == 40 {
				break
			}
			fmt.Printf("%s %dMiB %s\n", table.name, table.m[k]>>20, k)
		}
	}
}
