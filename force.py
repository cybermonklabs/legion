"""The forcing of line 315. evict DIR: push every tracked file of the checkout out of the page cache. load FILE N: N processes read
1 MiB blocks of FILE at random places past the page cache until they are stopped, so that every read of the test waits for the disk."""
import mmap, os, random, subprocess, sys

BLOCK = 1 << 20
what = sys.argv[1]
if what == "evict":
    n = 0
    for d in sys.argv[2:]:
        for f in subprocess.run(["git", "-C", d, "ls-files", "-z"], stdout=subprocess.PIPE, check=True).stdout.split(b"\0"):
            p = os.path.join(os.fsencode(d), f)
            if not f or os.path.islink(p) or not os.path.isfile(p):
                continue
            fd = os.open(p, os.O_RDONLY)
            os.posix_fadvise(fd, 0, 0, os.POSIX_FADV_DONTNEED)
            os.close(fd)
            n += 1
    print("evicted", n)
elif what == "load":
    path, count = sys.argv[2], int(sys.argv[3])
    size = os.path.getsize(path) // BLOCK
    for i in range(count):
        if os.fork() == 0:
            random.seed(i)
            fd = os.open(path, os.O_RDONLY | os.O_DIRECT)
            block = mmap.mmap(-1, BLOCK)
            while True:
                os.preadv(fd, [block], random.randrange(size) * BLOCK)
    try:
        while True:
            os.wait()
    except (KeyboardInterrupt, ChildProcessError):
        pass
elif what == "cached":
    import ctypes
    libc = ctypes.CDLL(None, use_errno=True); held = total = 0
    for f in subprocess.run(["git", "-C", sys.argv[2], "ls-files", "-z"], stdout=subprocess.PIPE, check=True).stdout.split(b"\0")[:: int(sys.argv[3])]:
        p = os.path.join(os.fsencode(sys.argv[2]), f)
        if not f or os.path.islink(p) or not os.path.isfile(p) or not os.path.getsize(p):
            continue
        fd = os.open(p, os.O_RDONLY); s = os.fstat(fd).st_size; m = mmap.mmap(fd, s, prot=mmap.PROT_READ | mmap.PROT_WRITE, flags=mmap.MAP_PRIVATE)
        k = (s + 4095) // 4096; v = (ctypes.c_ubyte * k)()
        libc.mincore(ctypes.c_void_p(ctypes.addressof(ctypes.c_char.from_buffer(m))), ctypes.c_size_t(s), v)
        held += sum(x & 1 for x in v); total += k; os.close(fd)
    print(f"cached {held} of {total} pages in the sample")
elif what == "sample":
    import time
    row = lambda: next([int(x) for x in l.split()[3:7]] for l in open("/proc/diskstats") if l.split()[2] == sys.argv[3])
    a, t = row(), time.time()
    with open(sys.argv[2], "w", buffering=1) as out:
        while True:
            time.sleep(1); b, u = row(), time.time(); n = b[0] - a[0]
            out.write(f"{u:.1f} {n / (u - t):.0f} reads/s {(b[2] - a[2]) / 2048 / (u - t):.0f} MB/s {(b[3] - a[3]) / n if n else 0:.1f} ms\n"); a, t = b, u
