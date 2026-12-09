#!/usr/bin/env python3
from mutation import main

CHANGES = [('packages/daemon/internal/daemon/outbox.go', '\tif listenerWait := notify.RetryAfter(cause, now); listenerWait > 0 {\n', '\tif listenerWait := time.Duration(0); listenerWait > 0 {\n')]

if __name__ == "__main__":
    main(CHANGES)
