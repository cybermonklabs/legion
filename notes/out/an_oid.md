You are right. Fixed in `05e96d3b89`. The trace now keeps two facts of a table. `dropped` means that its OID is gone, and this loop uses it. `gone` means that no relation has its name either, and the busy rule uses it.

Your example is a case that passes, and it fails with the old reading (`f78d6d80bc`, run `20270102T063628Z-f78d6d80bc10-d520`). The guide says how a table counts whose name another relation takes.
