#!/usr/bin/env python3
from mutation import main

CHANGES = [('packages/daemon/internal/notify/notify.go', '\t\tif bodyWait := httpwait.Seconds(uint64(ra.BodySeconds)); bodyWait > wait {\n', '\t\tif bodyWait := time.Duration(ra.BodySeconds) * time.Second; bodyWait > wait {\n')]

if __name__ == "__main__":
    main(CHANGES)
