package daemon

import "os"

var judgeFaultNow = os.Getenv("JUDGE_FAULT")

func judgeFault(name string) bool { return judgeFaultNow == name }
