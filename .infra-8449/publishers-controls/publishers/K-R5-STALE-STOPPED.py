#!/usr/bin/env python3
from mutation import main

CHANGES = [('packages/daemon/internal/daemon/outbox.go', '\t\tif err := r.endUndeliveredNotice(ctx, row, tree.root.Key, payload, notice, key, architect, "it stopped with its finished tree"); err != nil {\n\t\t\treturn err\n\t\t}', '\t\tif err := r.parkDecision(ctx, row.Issue, tree.root.Key, payload, key, row.ID); err != nil {\n\t\t\treturn err\n\t\t}\n\t\tif err := r.tellControllerOfKeptPod(ctx, row.Issue, row.ID, notice, key, architect, "it stopped with its finished tree"); err != nil {\n\t\t\treturn err\n\t\t}')]

if __name__ == "__main__":
    main(CHANGES)
