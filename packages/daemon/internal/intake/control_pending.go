package intake

import "sync"

// PendingFirstMessages holds the role tokens whose kept first message waits for a holder.
var PendingFirstMessages sync.Map
