package catchup

import (
	"fmt"
	"os"
	"runtime"
	"strings"
	"time"
)

func raceTrace(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "\nRACE %d %s\n", time.Now().UnixMicro(), fmt.Sprintf(format, args...))
}

func raceCaller() string {
	pc, _, line, _ := runtime.Caller(2)
	name := runtime.FuncForPC(pc).Name()
	return fmt.Sprintf("%s:%d", name[strings.LastIndex(name, "/")+1:], line)
}
