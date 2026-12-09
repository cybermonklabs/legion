#!/usr/bin/env python3
from mutation import main

CHANGES = [('packages/pi-legion/src/stall-teller.ts', '        beforeSend();\n', '')]

if __name__ == "__main__":
    main(CHANGES)
