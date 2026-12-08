# A daemon test writes a file it then executes with `internal/execfile`

In a package of the daemon module whose tests run beside each other (`cmd/legion`, `internal/daemon`, `internal/ghroute`, `internal/intake`, `internal/launcher`, `internal/leakguard`, `internal/runtime/sandbox`, `internal/workspace`), a test writes a file it or its program then executes (a stand-in git, gh, jj or curl, a wrapper on a PATH) with `packages/daemon/internal/execfile` (`execfile.Write`, `execfile.Append`), never `os.WriteFile` or an `os.OpenFile` of its own.
A child another test forks while the file is open for writing holds the write descriptor until its own exec, and the kernel refuses to exec a file open for writing:
`fork/exec …: text file busy` (ETXTBSY, Go issue 22315), which a serial run never meets.
`execfile.Write` and `execfile.Append` are `programfile.Write` and `programfile.Append` (section "A file a test runs"), which hold `syscall.ForkLock` for reading from the open to the close, so no fork lands in between;
`Write` gives the file its mode exactly, not less the umask.
Code a test runs that writes such a file calls `programfile.Write` itself (`internal/runtime/workerbin`'s scripts, `internal/leakguard`'s private copy of the shared check).
A file no program executes (a token, a configuration, a record) needs neither.
