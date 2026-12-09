#!/usr/bin/env python3
from mutation import main

CHANGES = [('packages/pi-legion/src/stall-teller.ts', '      if (pastCap(failed, againInMs)) return;\n', '      if (failure.kind !== "rate-limited" && pastCap(failed, againInMs)) return;\n'), ('packages/pi-legion/src/stall-teller.ts', '      if (pastCap(failed, 0)) return;\n', '      if (failure.kind !== "rate-limited" && pastCap(failed, 0)) return;\n')]

if __name__ == "__main__":
    main(CHANGES)
