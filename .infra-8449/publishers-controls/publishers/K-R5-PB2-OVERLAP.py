#!/usr/bin/env python3
from mutation import main

CHANGES = [('packages/pi-shared/src/phase-reminder.ts', '      if (waitMs > 0) {\n        reportNotBefore = Math.max(reportNotBefore ?? 0, repliedAt + waitMs);\n        writeEntry();\n      }', '      reportNotBefore = waitMs > 0 ? repliedAt + waitMs : undefined;\n      writeEntry();')]

if __name__ == "__main__":
    main(CHANGES)
