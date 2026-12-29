package agentwire

import "runtime/metrics"

var healthSamples = [...]string{
	"/sched/goroutines:goroutines",
	"/gc/heap/live:bytes",
	"/memory/classes/total:bytes",
	"/gc/gomemlimit:bytes",
}

func RuntimeHealth() Health {
	samples := make([]metrics.Sample, len(healthSamples))
	for index, name := range healthSamples {
		samples[index].Name = name
	}
	metrics.Read(samples)
	value := func(index int) uint64 {
		if samples[index].Value.Kind() != metrics.KindUint64 {
			return 0
		}
		return samples[index].Value.Uint64()
	}
	return Health{
		Goroutines:       int(value(0)),
		HeapLiveBytes:    value(1),
		TotalBytes:       value(2),
		MemoryLimitBytes: value(3),
	}
}
