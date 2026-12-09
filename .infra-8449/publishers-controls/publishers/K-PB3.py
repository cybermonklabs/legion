#!/usr/bin/env python3
from mutation import main

CHANGES = [('packages/pi-legion/src/stall-teller.ts', '      if (stop !== undefined) throw new Error(stop.message);\n', '')]

if __name__ == "__main__":
    main(CHANGES)
