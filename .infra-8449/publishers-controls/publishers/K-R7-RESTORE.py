#!/usr/bin/env python3
from mutation import main

CHANGES = [('packages/pi-shared/src/phase-stall.ts', '    ...(report.reportNotBefore === undefined ? {} : { reportNotBefore: report.reportNotBefore }),\n', '')]

if __name__ == "__main__":
    main(CHANGES)
