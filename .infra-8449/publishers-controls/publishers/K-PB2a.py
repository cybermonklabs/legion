#!/usr/bin/env python3
from mutation import main

CHANGES = [('packages/pi-legion/src/stall-teller.ts', '    for (let failed = 1; ; failed += 1) {\n', '    for (let failed = 1; ; failed += 1) {\n      if (failure.kind === "rate-limited" && failed >= 4) return;\n')]

if __name__ == "__main__":
    main(CHANGES)
