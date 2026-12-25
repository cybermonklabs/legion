package api

// 20261225182957 daemon-memory-reads: GET /legion/v1/operator/heap serves a Go heap profile as
// application/octet-stream with Cache-Control: no-store to the existing operator bearer.
// GET /healthz adds X-Legion-Resident-Memory-Bytes and X-Legion-Peak-Resident-Memory-Bytes
// when procfs reports both values. It keeps its existing status and JSON body.
// The daemon's metrics listener reports the same measurements as process_resident_memory_bytes
// and process_peak_resident_memory_bytes. These reads let operators inspect memory during a spike.
const daemonMemoryReadsContract = 20261225182957

func init() {
	registerEntry(contractEntry{id: daemonMemoryReadsContract, slug: "daemon-memory-reads"})
}
