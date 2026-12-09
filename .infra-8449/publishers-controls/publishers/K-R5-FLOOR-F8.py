#!/usr/bin/env python3
from mutation import main

CHANGES = [('packages/daemon/internal/record/store.go', '\tfor _, key := range keys {\n\t\tif err := endLogicalNotice(ctx, tx, key, 0, time.Now().UTC()); err != nil {\n\t\t\treturn err\n\t\t}\n\t}', '\t_ = keys')]

if __name__ == "__main__":
    main(CHANGES)
