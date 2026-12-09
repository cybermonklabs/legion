#!/usr/bin/env python3
from mutation import main

CHANGES = [('packages/pi-legion/src/stall-teller.ts', '  return status >= 400 && !outage(status);', '  return status >= 400 && status !== 408 && status !== 429;')]

if __name__ == "__main__":
    main(CHANGES)
