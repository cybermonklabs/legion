package agent

import "strings"

// hookReply exercises process faults without offering tools to prose. Only a
// test server turns these hooks on for its own worker.
func hookReply(reply string) {
	switch {
	case strings.Contains(reply, "[[test_hang]]"):
		select {}
	case strings.Contains(reply, "[[test_panic]]"):
		panic("test panic in run")
	case strings.Contains(reply, "[[test_crash]]"):
		go panic("test panic outside any run")
		select {}
	}
}
