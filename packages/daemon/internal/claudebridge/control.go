package claudebridge

import "os"

func isControl(name string) bool { return os.Getenv("LEGION_CONTROL") == name }
