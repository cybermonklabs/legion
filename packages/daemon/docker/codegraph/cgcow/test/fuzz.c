#define _POSIX_C_SOURCE 200809L
#include <errno.h>
#include <fcntl.h>
#include <inttypes.h>
#include <sqlite3.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <unistd.h>

#define BLOCK 4096
#define RANGE (BLOCK * 32)

static unsigned sequence, step;
static uint64_t rng;

static void fail(const char *message, sqlite3_int64 offset, int a, int b) {
    fprintf(stderr, "sequence=%u step=%u: %s at %" PRId64 " (%d vs %d)\n",
            sequence, step, message, (int64_t)offset, a, b);
    exit(1);
}

static unsigned random_below(unsigned limit) {
    rng ^= rng >> 12;
    rng ^= rng << 25;
    rng ^= rng >> 27;
    return (unsigned)((rng * UINT64_C(2685821657736338717)) % limit);
}

static void sql_ok(sqlite3 *db, int rc) {
    if (rc == SQLITE_OK) return;
    fprintf(stderr, "SQLite: %s\n", db ? sqlite3_errmsg(db) : sqlite3_errstr(rc));
    exit(1);
}

static void exec(sqlite3 *db, const char *sql) {
    sql_ok(db, sqlite3_exec(db, sql, NULL, NULL, NULL));
}

static void copy_base(const char *base, const char *target) {
    int in = open(base, O_RDONLY);
    int out = open(target, O_WRONLY | O_CREAT | O_TRUNC, 0600);
    char buf[BLOCK];
    if (in < 0 || out < 0) fail("open base copy", 0, errno, 0);
    ssize_t n;
    while ((n = read(in, buf, sizeof(buf))) > 0)
        if (write(out, buf, (size_t)n) != n) fail("write base copy", 0, errno, 0);
    if (n < 0 || close(in) || close(out)) fail("close base copy", 0, errno, 0);
}

typedef struct {
    sqlite3_filename name;
    sqlite3_file *file;
} OpenFile;

static OpenFile open_file(const char *vfs_name, const char *path) {
    sqlite3_vfs *vfs = sqlite3_vfs_find(vfs_name);
    if (!vfs) fail("VFS unavailable", 0, 0, 0);
    char *full = malloc((size_t)vfs->mxPathname + 1);
    if (!full) abort();
    sql_ok(NULL, vfs->xFullPathname(vfs, path, vfs->mxPathname + 1, full));
    OpenFile opened = {
        .name = sqlite3_create_filename(full, "", "", 0, NULL),
        .file = calloc(1, (size_t)vfs->szOsFile),
    };
    free(full);
    if (!opened.name || !opened.file) abort();
    sql_ok(NULL, vfs->xOpen(vfs, opened.name, opened.file, SQLITE_OPEN_MAIN_DB | SQLITE_OPEN_READWRITE, NULL));
    sql_ok(NULL, opened.file->pMethods->xLock(opened.file, SQLITE_LOCK_SHARED));
    sql_ok(NULL, opened.file->pMethods->xLock(opened.file, SQLITE_LOCK_EXCLUSIVE));
    return opened;
}

static void close_file(OpenFile opened) {
    sql_ok(NULL, opened.file->pMethods->xUnlock(opened.file, SQLITE_LOCK_NONE));
    sql_ok(NULL, opened.file->pMethods->xClose(opened.file));
    sqlite3_free_filename(opened.name);
    free(opened.file);
}

static void compare_read(sqlite3_file *unix_file, sqlite3_file *cow_file, int n, sqlite3_int64 offset) {
    unsigned char a[2 * BLOCK], b[2 * BLOCK];
    memset(a, 0x11, (size_t)n);
    memset(b, 0x22, (size_t)n);
    int ar = unix_file->pMethods->xRead(unix_file, a, n, offset);
    int br = cow_file->pMethods->xRead(cow_file, b, n, offset);
    if (ar != br) fail("xRead status differs", offset, ar, br);
    if (ar != SQLITE_OK && ar != SQLITE_IOERR_SHORT_READ) fail("unexpected xRead failure", offset, ar, br);
    if (memcmp(a, b, (size_t)n)) {
        int i = 0;
        while (a[i] == b[i]) i++;
        fail("byte differs", offset + i, a[i], b[i]);
    }
}

static void compare_files(sqlite3_file *unix_file, sqlite3_file *cow_file) {
    sqlite3_int64 a = -1, b = -1;
    sql_ok(NULL, unix_file->pMethods->xFileSize(unix_file, &a));
    sql_ok(NULL, cow_file->pMethods->xFileSize(cow_file, &b));
    if (a != b) fail("file size differs", 0, (int)a, (int)b);
    for (sqlite3_int64 i = 0; i < a; i += 2 * BLOCK)
        compare_read(unix_file, cow_file, 2 * BLOCK, i);
    compare_read(unix_file, cow_file, 23, a + 1);
}

static void write_both(sqlite3_file *unix_file, sqlite3_file *cow_file, int n, sqlite3_int64 offset) {
    unsigned char buf[2 * BLOCK];
    for (int i = 0; i < n; i++) buf[i] = (unsigned char)random_below(256);
    sql_ok(NULL, unix_file->pMethods->xWrite(unix_file, buf, n, offset));
    sql_ok(NULL, cow_file->pMethods->xWrite(cow_file, buf, n, offset));
}

static void truncate_both(sqlite3_file *unix_file, sqlite3_file *cow_file, sqlite3_int64 size) {
    sql_ok(NULL, unix_file->pMethods->xTruncate(unix_file, size));
    sql_ok(NULL, cow_file->pMethods->xTruncate(cow_file, size));
}

int main(int argc, char **argv) {
    if (argc != 5) {
        fprintf(stderr, "usage: %s EXTENSION SCRATCH SEQUENCES STEPS\n", argv[0]);
        return 2;
    }
    unsigned sequences = (unsigned)strtoul(argv[3], NULL, 10);
    unsigned steps = (unsigned)strtoul(argv[4], NULL, 10);
    if (!sequences || !steps) return 2;
    char *base = sqlite3_mprintf("%s/base.db", argv[2]);
    char *frozen = sqlite3_mprintf("%s/frozen.db", argv[2]);
    char *plain = sqlite3_mprintf("%s/plain.db", argv[2]);
    char *pointer = sqlite3_mprintf("%s/codegraph.db", argv[2]);
    sqlite3 *db = NULL, *loader = NULL;
    sql_ok(db, sqlite3_open_v2(base, &db, SQLITE_OPEN_READWRITE | SQLITE_OPEN_CREATE, "unix"));
    exec(db, "CREATE TABLE t(x); INSERT INTO t VALUES (zeroblob(32768))");
    sql_ok(NULL, sqlite3_close(db));
    copy_base(base, frozen);
    sql_ok(loader, sqlite3_open(":memory:", &loader));
    sql_ok(loader, sqlite3_enable_load_extension(loader, 1));
    char *error = NULL;
    if (sqlite3_load_extension(loader, argv[1], NULL, &error) != SQLITE_OK) {
        fprintf(stderr, "load extension: %s\n", error ? error : "unknown error");
        return 1;
    }
    sqlite3_stmt *attach = NULL;
    sql_ok(loader, sqlite3_prepare_v2(loader, "SELECT cgcow_attach(?, ?)", -1, &attach, NULL));
    sql_ok(loader, sqlite3_bind_text(attach, 1, pointer, -1, SQLITE_STATIC));
    sql_ok(loader, sqlite3_bind_text(attach, 2, base, -1, SQLITE_STATIC));
    for (sequence = 0; sequence < sequences; sequence++) {
        rng = (uint64_t)sequence + 27;
        int rc = sqlite3_step(attach);
        if (rc != SQLITE_ROW) fail(sqlite3_errmsg(loader), 0, rc, SQLITE_ROW);
        sql_ok(loader, sqlite3_reset(attach));
        copy_base(frozen, plain);
        OpenFile u = open_file("unix", plain), c = open_file("cgcow", pointer);
        step = 0;
        char *vfs_name = NULL;
        sql_ok(NULL, c.file->pMethods->xFileControl(c.file, SQLITE_FCNTL_VFSNAME, &vfs_name));
        if (!vfs_name || strcmp(vfs_name, "cgcow")) fail("candidate is not a cow file", 0, 0, 0);
        sqlite3_free(vfs_name);
        int capabilities = c.file->pMethods->xDeviceCharacteristics(c.file);
        if (capabilities != SQLITE_IOCAP_SUBPAGE_READ)
            fail("unexpected cow file capabilities", 0, capabilities, SQLITE_IOCAP_SUBPAGE_READ);
        compare_read(u.file, c.file, 19, BLOCK - 11);
        compare_files(u.file, c.file);
        step++;
        write_both(u.file, c.file, 19, BLOCK + 13);
        compare_files(u.file, c.file);
        step++;
        truncate_both(u.file, c.file, BLOCK + 23);
        compare_files(u.file, c.file);
        step++;
        write_both(u.file, c.file, 29, RANGE + 2);
        compare_files(u.file, c.file);
        for (step = 4; step < steps + 4; step++) {
            unsigned offset = random_below(RANGE);
            int n = 1 + (int)random_below(2 * BLOCK);
            unsigned op = random_below(20);
            if (op < 10) {
                write_both(u.file, c.file, n, offset);
            } else if (op < 16) {
                truncate_both(u.file, c.file, offset);
            } else if (op < 19) {
                compare_read(u.file, c.file, n, offset);
            } else {
                sql_ok(NULL, u.file->pMethods->xSync(u.file, SQLITE_SYNC_NORMAL));
                sql_ok(NULL, c.file->pMethods->xSync(c.file, SQLITE_SYNC_NORMAL));
            }
            compare_files(u.file, c.file);
        }
        close_file(u);
        close_file(c);
        OpenFile original = open_file("unix", frozen), shared = open_file("unix", base);
        compare_files(original.file, shared.file);
        close_file(original);
        close_file(shared);
    }
    sql_ok(loader, sqlite3_finalize(attach));
    sql_ok(NULL, sqlite3_close(loader));
    sqlite3_free(base);
    sqlite3_free(frozen);
    sqlite3_free(plain);
    sqlite3_free(pointer);
    printf("SQLite %s: %u sequences, %llu operations, zero byte/size differences\n", sqlite3_libversion(),
           sequences, (unsigned long long)sequences * (steps + 3));
    return 0;
}
