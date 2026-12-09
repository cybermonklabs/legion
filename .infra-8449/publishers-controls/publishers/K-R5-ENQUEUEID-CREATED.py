#!/usr/bin/env python3
from mutation import main

CHANGES = [('packages/daemon/internal/record/store.go', '\tif !row.CreatedAt.IsZero() {\n\t\tcreated = &row.CreatedAt\n\t}', '\tif false && !row.CreatedAt.IsZero() {\n\t\tcreated = &row.CreatedAt\n\t}')]

if __name__ == "__main__":
    main(CHANGES)
