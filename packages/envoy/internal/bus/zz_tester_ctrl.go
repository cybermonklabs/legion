package bus

import (
	"os"
	"sync"
)

func testerCtrl(id string) bool { return os.Getenv("TESTER_CTRL") == id }

var TesterPublisherOrigins sync.Map
