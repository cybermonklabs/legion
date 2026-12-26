package api

// 20261225182957 daemon-memory-reads: GET /legion/v1/operator/heap requires the operator
// bearer and a loopback socket peer. It serves a complete Go heap profile within
// a response budget based on profiler bucket size, as application/octet-stream
// with Cache-Control: no-store and Content-Length.
// HEAD is refused with 405. Busy captures and attempts less than three seconds apart
// return 429. Capture requires a verified encoding budget above a 512 MiB
// memory cgroup reserve and a socket that supports write deadlines. The five-second
// write deadline starts just before sending the response.
// GET /healthz adds X-Legion-Resident-Memory-Bytes and X-Legion-Peak-Resident-Memory-Bytes
// when procfs reports both values. It keeps its existing status and JSON body.
// The daemon's metrics listener reports the same measurements as process_resident_memory_bytes
// and process_peak_resident_memory_bytes. These reads let operators inspect memory during a spike.
const daemonMemoryReadsContract = 20261225182957

func init() {
	registerEntry(contractEntry{id: daemonMemoryReadsContract, slug: "daemon-memory-reads"})
}
