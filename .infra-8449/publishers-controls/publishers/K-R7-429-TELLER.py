#!/usr/bin/env python3
from mutation import main

CHANGES = [('packages/pi-legion/src/stall-teller.ts', '  return status >= 400 && !outage(status);\n', '  if (status === 429 && error.reason !== "sender_rate_limited") return true;\n  return status >= 400 && !outage(status);\n')]

if __name__ == "__main__":
    main(CHANGES)
