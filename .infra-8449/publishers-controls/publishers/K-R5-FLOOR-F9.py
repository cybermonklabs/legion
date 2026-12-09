#!/usr/bin/env python3
from mutation import main

CHANGES = [('packages/daemon/internal/daemon/notice_routing.go', '\tif state.Ended {\n\t\treturn record.ErrNoticeEnded\n\t}', '\tif false && state.Ended {\n\t\treturn record.ErrNoticeEnded\n\t}'), ('packages/daemon/internal/daemon/outbox_send.go', '\tif state.Ended {\n\t\treturn record.ErrNoticeEnded\n\t}', '\tif false && state.Ended {\n\t\treturn record.ErrNoticeEnded\n\t}')]

if __name__ == "__main__":
    main(CHANGES)
