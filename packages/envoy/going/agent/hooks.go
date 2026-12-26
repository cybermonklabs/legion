package agent

import "strings"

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
