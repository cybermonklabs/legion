#!/usr/bin/env python3
from mutation import main

CHANGES = [('packages/daemon/internal/notify/notify.go', '\tif refused.Status < http.StatusBadRequest || httpoutage.Is(refused.Status) {\n', '\tif refused.Status == http.StatusTooManyRequests && refused.Code != ReasonSenderRateLimited {\n\t\treturn refused, true\n\t}\n\tif refused.Status < http.StatusBadRequest || httpoutage.Is(refused.Status) {\n')]

if __name__ == "__main__":
    main(CHANGES)
