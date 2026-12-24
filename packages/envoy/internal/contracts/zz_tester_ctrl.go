package contracts

import "os"

func testerCtrl(id string) bool { return os.Getenv("TESTER_CTRL") == id }
