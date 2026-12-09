#!/usr/bin/env python3
from mutation import main

CHANGES = [('packages/daemon/internal/daemon/kept_role_message.go', '\t\tif m.refusalUndelivered {\n', '\t\tif false && m.refusalUndelivered {\n')]

if __name__ == "__main__":
    main(CHANGES)
