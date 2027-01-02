#ifndef _GNU_SOURCE
#define _GNU_SOURCE
#endif
#ifndef _FILE_OFFSET_BITS
#define _FILE_OFFSET_BITS 64
#endif
#include "sqlite3ext.h"

#include <dirent.h>
#include <errno.h>
#include <fcntl.h>
#include <limits.h>
#include <signal.h>
#include <stdatomic.h>
#include <stdbool.h>
#include <stddef.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/file.h>
#include <sys/mman.h>
#include <sys/stat.h>
#include <time.h>
#include <unistd.h>

static _Atomic(const sqlite3_api_routines *) sqlite3_api;

#define POINTER_MAGIC "CGCOW-POINTER-1\n"
#define CONTAINER_MAGIC "CGCOW-CONTAINER1"
#define CONTAINER_VERSION 2
#define CONTAINER_SUFFIX ".cgcow-"
#define SQLITE_MAGIC "SQLite format 3"
#define ID_LEN 32
#define NAME_SUFFIX_LEN (sizeof(CONTAINER_SUFFIX) - 1 + ID_LEN)
#define BLOCK 4096
#define BITMAP_BYTES (2 << 20)
#define DATA_OFFSET ((BLOCK + BITMAP_BYTES + 65535) & ~65535)
#define MAX_SIZE ((uint64_t)BITMAP_BYTES * 8 * BLOCK)

/* The container header uses little-endian fields at fixed offsets. */
#if __BYTE_ORDER__ != __ORDER_LITTLE_ENDIAN__
#error cgcow containers require a little-endian host
#endif

typedef struct {
    char magic[16];
    uint32_t version, block_size, bitmap_offset, bitmap_bytes;
    uint64_t data_offset, logical_size, base_limit, base_size;
    unsigned char first_hash[32], last_hash[32];
    char id[ID_LEN + 1];
    uint8_t base_is_link;
    uint8_t reserved[6];
    uint64_t created;
    char base_path[3840];
    uint64_t reserved_device, base_ino;
    int64_t base_mtime_sec, base_mtime_nsec;
} Header;

_Static_assert(sizeof(Header) <= BLOCK, "container header must fit in one block");
_Static_assert(offsetof(Header, logical_size) == 40, "version 1 size offset");
_Static_assert(offsetof(Header, base_limit) == 48, "version 1 base limit offset");
_Static_assert(offsetof(Header, base_path) == 176, "version 1 base path offset");
_Static_assert(__atomic_always_lock_free(8, 0), "shared sizes require lock-free atomics");
_Static_assert(__atomic_always_lock_free(1, 0), "shared bitmap requires lock-free atomics");

typedef struct MappingFd MappingFd;
struct MappingFd {
    MappingFd *next;
    dev_t dev;
    ino_t ino;
    int readonly_fd, writable_fd;
    unsigned refs;
#ifdef CGCOW_FAULT_SKIP_MAP_SYNC
    Header *private_header;
    atomic_bool map_dirty;
#endif
};

typedef enum { MAIN, WAL, JOURNAL } FileKind;
typedef enum { WAL_WRITE_UNLOCKED, WAL_WRITE_UNCHECKED, WAL_WRITE_VERIFIED } WalWriteState;

typedef struct CowFile CowFile;
struct CowFile {
    sqlite3_file file;
    sqlite3_file *real;
    FileKind kind;
    Header *header;
    MappingFd *mapping;
    int base_fd, mapping_fd;
    const char *path;
    uint8_t allocated_bitmap[BITMAP_BYTES / BLOCK / 8];
    bool readonly;
    char *mirror;
    CowFile *wal_main;
    WalWriteState wal_write_state;
    struct stat wal_owner;
    sqlite3_int64 mirror_bytes;
    time_t mirror_second;
    bool mirror_after_sync;
    time_t pointer_progress_second;
#ifdef CGCOW_TEST_HOOKS
    char *checkpoint_wal;
#endif
};

static sqlite3_vfs cow_vfs;
static sqlite3_vfs *unix_vfs;
static sqlite3_mutex *vfs_mutex;
static MappingFd *mapping_fds;

static void reap_retired(const char *path);
static void reap_orphans(const char *path);
static size_t generation_prefix(const char *container);
static bool has_pointer(const char *container, char *pointer, size_t capacity);
static const char *base_reference(const Header *h, const char *container, char resolved[PATH_MAX]);
static int mirror_size(CowFile *f, bool wrote);

static uint64_t blocks_for(uint64_t size) {
    return (size + BLOCK - 1) / BLOCK;
}

static uint64_t load_size(const uint64_t *size) {
    return __atomic_load_n(size, __ATOMIC_ACQUIRE);
}

static void store_size(uint64_t *size, uint64_t value) {
    __atomic_store_n(size, value, __ATOMIC_RELEASE);
}

static uint8_t *bitmap(Header *header) {
    return (uint8_t *)header + BLOCK;
}

static bool bit_is_set(Header *header, uint64_t block) {
    return (__atomic_load_n(&bitmap(header)[block / 8], __ATOMIC_ACQUIRE) &
            (1u << (block % 8))) != 0;
}

static void clear_bits(Header *header, uint64_t first, uint64_t end) {
    while (first < end) {
        uint64_t byte = first / 8;
        unsigned limit = end - byte * 8 < 8 ? (unsigned)(end - byte * 8) : 8;
        unsigned mask = ((1u << limit) - 1) & ~((1u << (first % 8)) - 1);
        if (__atomic_load_n(&bitmap(header)[byte], __ATOMIC_RELAXED) & mask)
            __atomic_fetch_and(&bitmap(header)[byte], (uint8_t)~mask, __ATOMIC_RELEASE);
        first = (byte + 1) * 8;
    }
}

static bool id_valid(const char *id) {
    for (int i = 0; i < ID_LEN; i++)
        if (id[i] == '\0' || !strchr("0123456789abcdef", id[i])) return false;
    return id[ID_LEN] == '\0';
}

static const char *filename(const char *path) {
    const char *slash = strrchr(path, '/');
    return slash ? slash + 1 : path;
}

static int refuse(const char *reason, const char *path) {
    fprintf(stderr, "cgcow: %s: %s\n", reason, path);
    return SQLITE_CANTOPEN;
}

static ssize_t pread_all(int fd, void *buf, size_t size, off_t offset) {
    size_t got = 0;
    while (got < size) {
        ssize_t n = pread(fd, (char *)buf + got, size - got, offset + (off_t)got);
        if (n < 0 && errno == EINTR) continue;
        if (n < 0) return -1;
        if (n == 0) break;
        got += (size_t)n;
    }
    return (ssize_t)got;
}

static int pwrite_all(int fd, const void *buf, size_t size, off_t offset) {
    size_t put = 0;
    while (put < size) {
        ssize_t n = pwrite(fd, (const char *)buf + put, size - put, offset + (off_t)put);
        if (n < 0 && errno == EINTR) continue;
        if (n <= 0) return -1;
        put += (size_t)n;
    }
    return 0;
}

/* SHA-256 as specified in FIPS 180-4, for the two base-file samples. */
static uint32_t rotate_right(uint32_t word, unsigned shift) {
    return (word >> shift) | (word << (32 - shift));
}

static void sha256_block(uint32_t state[8], const unsigned char input[64]) {
    static const uint32_t k[64] = {
        0x428a2f98,0x71374491,0xb5c0fbcf,0xe9b5dba5,0x3956c25b,0x59f111f1,0x923f82a4,0xab1c5ed5,
        0xd807aa98,0x12835b01,0x243185be,0x550c7dc3,0x72be5d74,0x80deb1fe,0x9bdc06a7,0xc19bf174,
        0xe49b69c1,0xefbe4786,0x0fc19dc6,0x240ca1cc,0x2de92c6f,0x4a7484aa,0x5cb0a9dc,0x76f988da,
        0x983e5152,0xa831c66d,0xb00327c8,0xbf597fc7,0xc6e00bf3,0xd5a79147,0x06ca6351,0x14292967,
        0x27b70a85,0x2e1b2138,0x4d2c6dfc,0x53380d13,0x650a7354,0x766a0abb,0x81c2c92e,0x92722c85,
        0xa2bfe8a1,0xa81a664b,0xc24b8b70,0xc76c51a3,0xd192e819,0xd6990624,0xf40e3585,0x106aa070,
        0x19a4c116,0x1e376c08,0x2748774c,0x34b0bcb5,0x391c0cb3,0x4ed8aa4a,0x5b9cca4f,0x682e6ff3,
        0x748f82ee,0x78a5636f,0x84c87814,0x8cc70208,0x90befffa,0xa4506ceb,0xbef9a3f7,0xc67178f2,
    };
    uint32_t w[64];
    for (int i = 0; i < 16; i++) {
        w[i] = (uint32_t)input[4*i] << 24 | (uint32_t)input[4*i+1] << 16 |
               (uint32_t)input[4*i+2] << 8 | input[4*i+3];
    }
    for (int i = 16; i < 64; i++) {
        uint32_t x = w[i-15], y = w[i-2];
        uint32_t s0 = rotate_right(x, 7) ^ rotate_right(x, 18) ^ (x >> 3);
        uint32_t s1 = rotate_right(y, 17) ^ rotate_right(y, 19) ^ (y >> 10);
        w[i] = w[i-16] + s0 + w[i-7] + s1;
    }
    uint32_t a = state[0], b = state[1], c = state[2], d = state[3];
    uint32_t e = state[4], f = state[5], g = state[6], h = state[7];
    for (int i = 0; i < 64; i++) {
        uint32_t sum1 = rotate_right(e, 6) ^ rotate_right(e, 11) ^ rotate_right(e, 25);
        uint32_t choose = (e & f) ^ (~e & g);
        uint32_t t1 = h + sum1 + choose + k[i] + w[i];
        uint32_t sum0 = rotate_right(a, 2) ^ rotate_right(a, 13) ^ rotate_right(a, 22);
        uint32_t majority = (a & b) ^ (a & c) ^ (b & c);
        h = g; g = f; f = e; e = d + t1;
        d = c; c = b; b = a; a = t1 + sum0 + majority;
    }
    state[0] += a; state[1] += b; state[2] += c; state[3] += d;
    state[4] += e; state[5] += f; state[6] += g; state[7] += h;
}

static void sha256_sample(const unsigned char *input, size_t len, unsigned char out[32]) {
    uint32_t state[8] = {
        0x6a09e667, 0xbb67ae85, 0x3c6ef372, 0xa54ff53a,
        0x510e527f, 0x9b05688c, 0x1f83d9ab, 0x5be0cd19,
    };
    size_t i = 0;
    for (; i + 64 <= len; i += 64) sha256_block(state, input + i);
    unsigned char tail[128] = {0};
    size_t remaining = len - i;
    memcpy(tail, input + i, remaining);
    tail[remaining] = 0x80;
    size_t padded = remaining < 56 ? 64 : 128;
    uint64_t bits = len * 8;
    for (i = 0; i < 8; i++) tail[padded - 1 - i] = (unsigned char)(bits >> (i * 8));
    for (i = 0; i < padded; i += 64) sha256_block(state, tail + i);
    for (i = 0; i < 32; i++) out[i] = (unsigned char)(state[i / 4] >> (24 - 8 * (i % 4)));
}

static bool base_hashes(int fd, uint64_t size, unsigned char first[32], unsigned char last[32]) {
    unsigned char buf[BLOCK];
    size_t sample = size < BLOCK ? (size_t)size : BLOCK;
    if (pread_all(fd, buf, sample, 0) != (ssize_t)sample ||
        sample < 100 || memcmp(buf, SQLITE_MAGIC, sizeof(SQLITE_MAGIC))) return false;
    unsigned page_size = ((unsigned)buf[16] << 8) | buf[17];
    if (page_size == 1) page_size = 65536;
    if (page_size < 512 || page_size > 65536 || (page_size & (page_size - 1)) ||
        size % page_size || (buf[18] != 1 && buf[18] != 2) ||
        (buf[19] != 1 && buf[19] != 2) || buf[21] != 64 || buf[22] != 32 || buf[23] != 32)
        return false;
    sha256_sample(buf, sample, first);
    if (pread_all(fd, buf, sample, (off_t)(size - sample)) != (ssize_t)sample) return false;
    sha256_sample(buf, sample, last);
    return true;
}

static bool base_sealed(int fd, const char *path) {
    unsigned char versions[2];
    if (pread_all(fd, versions, sizeof(versions), 18) != sizeof(versions) ||
        versions[0] != 1 || versions[1] != 1) return false;
    const char *const suffixes[] = { "-wal", "-journal" };
    for (size_t i = 0; i < sizeof(suffixes) / sizeof(*suffixes); i++) {
        char sidecar[PATH_MAX];
        struct stat st;
        int n = snprintf(sidecar, sizeof(sidecar), "%s%s", path, suffixes[i]);
        if (n < 0 || (size_t)n >= sizeof(sidecar) || lstat(sidecar, &st) == 0 || errno != ENOENT)
            return false;
    }
    return true;
}

#ifdef CGCOW_TEST_HOOKS
static bool hit_hook(const char *kind) {
    static _Atomic unsigned seen;
    const char *option = getenv("CGCOW_KILL_AT");
    if (getenv("CGCOW_TRACE_HOOKS")) fprintf(stderr, "cgcow test event: %s\n", kind);
    size_t len = strlen(kind);
    if (!option || strncmp(kind, option, len) || option[len] != ':') return false;
    return atomic_fetch_add_explicit(&seen, 1, memory_order_relaxed) + 1 == strtoul(option + len + 1, NULL, 10);
}

static void kill_here(const char *kind) {
    fprintf(stderr, "cgcow test hook: %s\n", kind);
    raise(SIGKILL);
}

static void hook(const char *kind) {
    if (hit_hook(kind)) kill_here(kind);
}
#else
#define hook(kind) ((void)0)
#endif

static MappingFd *find_mapping(const struct stat *st) {
    MappingFd *ref = mapping_fds;
    while (ref && (ref->dev != st->st_dev || ref->ino != st->st_ino)) ref = ref->next;
    return ref;
}

/* Closing any descriptor for an inode releases this process's POSIX locks on it.
 * Keep the mmap descriptors until every corresponding unix VFS handle closes. */
static MappingFd *acquire_mapping(const char *path, bool readonly, int *fd) {
    sqlite3_mutex_enter(vfs_mutex);
    struct stat st;
    if (lstat(path, &st) || !S_ISREG(st.st_mode)) {
        sqlite3_mutex_leave(vfs_mutex);
        return NULL;
    }
    MappingFd *ref = find_mapping(&st);
    if (!ref) {
        ref = sqlite3_malloc(sizeof(*ref));
        if (ref) *ref = (MappingFd){ .dev = st.st_dev, .ino = st.st_ino, .readonly_fd = -1, .writable_fd = -1 };
    }
    if (ref) {
        int *slot = readonly && ref->writable_fd < 0 ? &ref->readonly_fd : &ref->writable_fd;
        if (*slot < 0) {
            *slot = open(path, (readonly ? O_RDONLY : O_RDWR) | O_CLOEXEC | O_NOFOLLOW | O_NONBLOCK);
            if (*slot >= 0 && !ref->refs && flock(*slot, LOCK_SH | LOCK_NB)) {
                close(*slot);
                *slot = -1;
            }
        }
        if (*slot >= 0) {
            *fd = *slot;
            if (ref->refs++ == 0) {
                ref->next = mapping_fds;
                mapping_fds = ref;
            }
        } else {
            if (!ref->refs) sqlite3_free(ref);
            ref = NULL;
        }
    }
    sqlite3_mutex_leave(vfs_mutex);
    return ref;
}

static bool release_mapping(MappingFd *ref, int *close_rc) {
    (void)close_rc;
    sqlite3_mutex_enter(vfs_mutex);
    bool last = --ref->refs == 0;
    if (last) {
        MappingFd **link = &mapping_fds;
        while (*link != ref) link = &(*link)->next;
        *link = ref->next;
#ifdef CGCOW_FAULT_SKIP_MAP_SYNC
        if (ref->private_header) {
            if (atomic_load(&ref->map_dirty) &&
                (pwrite_all(ref->writable_fd, ref->private_header, BLOCK + BITMAP_BYTES, 0) ||
                 fdatasync(ref->writable_fd)) && *close_rc == SQLITE_OK)
                *close_rc = SQLITE_IOERR_WRITE;
            munmap(ref->private_header, DATA_OFFSET);
        }
#endif
        if (ref->readonly_fd >= 0) close(ref->readonly_fd);
        if (ref->writable_fd >= 0) close(ref->writable_fd);
        sqlite3_free(ref);
    }
    sqlite3_mutex_leave(vfs_mutex);
    return last;
}

static int wrapped_close(sqlite3_file *file) {
    CowFile *f = (CowFile *)file;
#ifndef CGCOW_FAULT_SKIP_MAP_SYNC
    if (f->header) munmap(f->header, DATA_OFFSET);
#endif
    if (f->base_fd >= 0) close(f->base_fd);
    int rc = f->real->pMethods->xClose(f->real);
    if (f->mapping && release_mapping(f->mapping, &rc)) reap_retired(f->path);
    sqlite3_free(f->mirror);
#ifdef CGCOW_TEST_HOOKS
    sqlite3_free(f->checkpoint_wal);
#endif
    f->file.pMethods = NULL;
    return rc;
}

static int read_block(CowFile *f, uint64_t block, uint64_t size, unsigned char *buf) {
    uint64_t start = block * BLOCK;
    size_t n = start >= size ? 0 : (size - start < BLOCK ? (size_t)(size - start) : BLOCK);
    if (n && bit_is_set(f->header, block)) {
        int rc = f->real->pMethods->xRead(f->real, buf, (int)n, DATA_OFFSET + (sqlite3_int64)start);
        if (rc != SQLITE_OK) return rc == SQLITE_IOERR_SHORT_READ ? SQLITE_IOERR_READ : rc;
    } else if (n && block < load_size(&f->header->base_limit)) {
        uint64_t from_base = f->header->base_size - start;
        if (from_base < n) {
            memset(buf + from_base, 0, n - from_base);
            n = (size_t)from_base;
        }
        if (pread_all(f->base_fd, buf, n, (off_t)start) != (ssize_t)n) return SQLITE_IOERR_READ;
    } else {
        n = 0;
    }
    memset(buf + n, 0, BLOCK - n);
    return SQLITE_OK;
}

static int allocate_bitmap_page(CowFile *f, uint64_t block) {
    unsigned page = (unsigned)(block / 8 / BLOCK);
    uint8_t mask = (uint8_t)(1u << (page % 8));
    if (f->allocated_bitmap[page / 8] & mask) return SQLITE_OK;
    /* Reserve backing space before a MAP_SHARED store could fault on a full disk. */
    int err = posix_fallocate(f->mapping_fd, BLOCK + (off_t)page * BLOCK, BLOCK);
    if (err) return err == ENOSPC ? SQLITE_FULL : SQLITE_IOERR_WRITE;
    f->allocated_bitmap[page / 8] |= mask;
    return SQLITE_OK;
}

static int write_block(CowFile *f, uint64_t block, const unsigned char *buf) {
    sqlite3_int64 slot = DATA_OFFSET + (sqlite3_int64)(block * BLOCK);
#ifdef CGCOW_TEST_HOOKS
    if (hit_hook("slot-write")) {
        int rc = f->real->pMethods->xWrite(f->real, buf, BLOCK / 2, slot);
        if (rc != SQLITE_OK) return rc;
        kill_here("slot-write");
    }
#endif
#ifdef CGCOW_FAULT_DROP_BLOCK
    const char *option = getenv("CGCOW_FAULT_BLOCK");
    if (option && *option >= '0' && *option <= '9') {
        char *end;
        unsigned long long target = strtoull(option, &end, 10);
        if (!*end && target == block) return SQLITE_OK;
    }
#endif
    int rc = allocate_bitmap_page(f, block);
    if (rc != SQLITE_OK) return rc;
    rc = f->real->pMethods->xWrite(f->real, buf, BLOCK, slot);
    if (rc != SQLITE_OK) return rc;
    hook("slot-bit");
    __atomic_fetch_or(&bitmap(f->header)[block / 8], (uint8_t)(1u << (block % 8)), __ATOMIC_RELEASE);
#ifdef CGCOW_FAULT_WRITE_BASE
    if (block * BLOCK < f->header->base_size) {
        char resolved[PATH_MAX];
        const char *base = base_reference(f->header, f->path, resolved);
        if (!base) return SQLITE_IOERR_WRITE;
        int fd = open(base, O_WRONLY | O_CLOEXEC);
        if (fd < 0) return SQLITE_IOERR_WRITE;
        int err = pwrite_all(fd, buf, BLOCK, (off_t)(block * BLOCK)) || fdatasync(fd);
        close(fd);
        if (err) return SQLITE_IOERR_WRITE;
    }
#endif
    return SQLITE_OK;
}

static int main_read(sqlite3_file *file, void *buffer, int count, sqlite3_int64 offset) {
    CowFile *f = (CowFile *)file;
    if (offset < 0 || count < 0) return SQLITE_IOERR_READ;
    uint64_t pos = (uint64_t)offset;
    uint64_t size = load_size(&f->header->logical_size);
    size_t nread = pos < size ? (size_t)(size - pos < (uint64_t)count ? size - pos : (uint64_t)count) : 0;
    unsigned char *out = buffer;
    unsigned char buf[BLOCK];
    for (size_t i = 0; i < nread;) {
        size_t start = pos % BLOCK;
        size_t n = nread - i < BLOCK - start ? nread - i : BLOCK - start;
        unsigned char *dest = n == BLOCK ? out + i : buf;
        int rc = read_block(f, pos / BLOCK, size, dest);
        if (rc != SQLITE_OK) return rc;
        if (dest == buf) memcpy(out + i, buf + start, n);
        i += n;
        pos += n;
    }
    if (nread == (size_t)count) return SQLITE_OK;
    memset(out + nread, 0, (size_t)count - nread);
    return SQLITE_IOERR_SHORT_READ;
}

static int extend_gap(CowFile *f, uint64_t size, uint64_t first_block) {
    if (first_block <= size / BLOCK) return SQLITE_OK;
    if (size % BLOCK) {
        unsigned char last[BLOCK];
        int rc = read_block(f, size / BLOCK, size, last);
        if (rc != SQLITE_OK) return rc;
        rc = write_block(f, size / BLOCK, last);
        if (rc != SQLITE_OK) return rc;
    }
    clear_bits(f->header, blocks_for(size), first_block);
    return SQLITE_OK;
}

/* CodeGraph watches the pointer and the WAL mirror. A checkpoint can write
 * many main-file pages while leaving both of their sizes untouched. */
static void touch_pointer_progress(CowFile *f) {
    time_t now = time(NULL);
    if (now == f->pointer_progress_second) return;
    f->pointer_progress_second = now;
    char pointer[PATH_MAX];
    if (has_pointer(f->path, pointer, sizeof(pointer))) {
        const struct timespec times[2] = {{ .tv_nsec = UTIME_OMIT }, { .tv_nsec = UTIME_NOW }};
        utimensat(AT_FDCWD, pointer, times, AT_SYMLINK_NOFOLLOW);
    }
}

static int main_write(sqlite3_file *file, const void *buffer, int count, sqlite3_int64 offset) {
    CowFile *f = (CowFile *)file;
    if (f->readonly) return SQLITE_READONLY;
    if (offset < 0 || count < 0) return SQLITE_IOERR_WRITE;
    if ((uint64_t)offset + (uint64_t)count > MAX_SIZE) return SQLITE_FULL;
    if (!count) return SQLITE_OK;
#ifdef CGCOW_FAULT_SKIP_MAP_SYNC
    atomic_store(&f->mapping->map_dirty, true);
#endif
#ifdef CGCOW_TEST_HOOKS
    bool checkpoint = access(f->checkpoint_wal, F_OK) == 0;
    hook(checkpoint ? "checkpoint" : "rollback-main");
#endif
    uint64_t pos = (uint64_t)offset;
    uint64_t old_size = load_size(&f->header->logical_size);
    int rc = extend_gap(f, old_size, pos / BLOCK);
    if (rc != SQLITE_OK) return rc;
    const unsigned char *in = buffer;
    unsigned char buf[BLOCK];
    while (count > 0) {
        size_t start = pos % BLOCK;
        int n = count < (int)(BLOCK - start) ? count : (int)(BLOCK - start);
        const unsigned char *data = in;
        if (n < BLOCK) {
            rc = read_block(f, pos / BLOCK, old_size, buf);
            if (rc != SQLITE_OK) return rc;
            memcpy(buf + start, in, (size_t)n);
            data = buf;
        }
        rc = write_block(f, pos / BLOCK, data);
        if (rc != SQLITE_OK) return rc;
        pos += (uint64_t)n;
        in += n;
        count -= n;
    }
    if (pos > old_size) store_size(&f->header->logical_size, pos);
    touch_pointer_progress(f);
#ifdef CGCOW_TEST_HOOKS
    hook(checkpoint ? "checkpoint" : "rollback-main");
    static _Atomic bool paused_checkpoint;
    if (checkpoint && getenv("CGCOW_PAUSE_CHECKPOINT") && !atomic_exchange(&paused_checkpoint, true))
        raise(SIGSTOP);
#endif
    return SQLITE_OK;
}

static int main_truncate(sqlite3_file *file, sqlite3_int64 length) {
    CowFile *f = (CowFile *)file;
    if (f->readonly) return SQLITE_READONLY;
    if (length < 0) return SQLITE_IOERR_TRUNCATE;
    if ((uint64_t)length > MAX_SIZE) return SQLITE_FULL;
#ifdef CGCOW_FAULT_SKIP_MAP_SYNC
    atomic_store(&f->mapping->map_dirty, true);
#endif
    uint64_t size = (uint64_t)length;
    uint64_t old_size = load_size(&f->header->logical_size);
    uint64_t end = blocks_for(size);
    hook("truncate");
    if (size > old_size) {
        int rc = extend_gap(f, old_size, end);
        if (rc != SQLITE_OK) return rc;
        store_size(&f->header->logical_size, size);
        return SQLITE_OK;
    }
    if (size < old_size && size % BLOCK) {
        unsigned char buf[BLOCK];
        int rc = read_block(f, end - 1, size, buf);
        if (rc != SQLITE_OK) return rc;
        rc = write_block(f, end - 1, buf);
        if (rc != SQLITE_OK) return rc;
    }
    hook("truncate");
    if (end < load_size(&f->header->base_limit)) {
        hook("truncate-base");
        store_size(&f->header->base_limit, end);
        hook("truncate-base");
    }
    store_size(&f->header->logical_size, size);
    hook("truncate");
    sqlite3_int64 physical;
    int rc = f->real->pMethods->xFileSize(f->real, &physical);
    if (rc != SQLITE_OK) return rc;
    if (physical > DATA_OFFSET) clear_bits(f->header, end, blocks_for((uint64_t)(physical - DATA_OFFSET)));
    rc = f->real->pMethods->xTruncate(f->real, DATA_OFFSET + (sqlite3_int64)(end * BLOCK));
    hook("truncate");
    return rc;
}

static int main_size(sqlite3_file *file, sqlite3_int64 *size) {
    *size = (sqlite3_int64)load_size(&((CowFile *)file)->header->logical_size);
    return SQLITE_OK;
}

static int lock_file(sqlite3_file *file, int lock) {
    sqlite3_file *real = ((CowFile *)file)->real;
    return real->pMethods->xLock(real, lock);
}

static int unlock_file(sqlite3_file *file, int lock) {
    sqlite3_file *real = ((CowFile *)file)->real;
    return real->pMethods->xUnlock(real, lock);
}

static int reserved_lock(sqlite3_file *file, int *held) {
    sqlite3_file *real = ((CowFile *)file)->real;
    return real->pMethods->xCheckReservedLock(real, held);
}

static int shm_map(sqlite3_file *file, int region, int size, int extend, void volatile **out) {
    sqlite3_file *real = ((CowFile *)file)->real;
    return real->pMethods->xShmMap(real, region, size, extend, out);
}

static int shm_lock(sqlite3_file *file, int offset, int n, int flags) {
    CowFile *f = (CowFile *)file;
    int rc = f->real->pMethods->xShmLock(f->real, offset, n, flags);
    /* SQLite's WAL_WRITE_LOCK occupies shared-memory lock byte zero. */
    if (offset == 0 && (flags & SQLITE_SHM_EXCLUSIVE)) {
        f->wal_write_state = rc == SQLITE_OK && (flags & SQLITE_SHM_LOCK)
            ? WAL_WRITE_UNCHECKED : WAL_WRITE_UNLOCKED;
    }
    return rc;
}

static void shm_barrier(sqlite3_file *file) {
    sqlite3_file *real = ((CowFile *)file)->real;
    real->pMethods->xShmBarrier(real);
}

static int shm_unmap(sqlite3_file *file, int delete_flag) {
    CowFile *f = (CowFile *)file;
    f->wal_write_state = WAL_WRITE_UNLOCKED;
    return f->real->pMethods->xShmUnmap(f->real, delete_flag);
}

static int file_control(sqlite3_file *file, int op, void *arg) {
    CowFile *f = (CowFile *)file;
    if (f->kind == MAIN) {
        switch (op) {
        case SQLITE_FCNTL_SIZE_HINT:
        case SQLITE_FCNTL_CHUNK_SIZE:
            return SQLITE_OK;
        case SQLITE_FCNTL_MMAP_SIZE:
            *(sqlite3_int64 *)arg = 0;
            return SQLITE_OK;
        case SQLITE_FCNTL_VFSNAME:
            *(char **)arg = sqlite3_mprintf("cgcow");
            return *(char **)arg ? SQLITE_OK : SQLITE_NOMEM;
        case SQLITE_FCNTL_HAS_MOVED: {
            int rc = f->real->pMethods->xFileControl(f->real, op, arg);
            int *moved = arg;
            char pointer[PATH_MAX];
            if (rc == SQLITE_OK && !*moved && generation_prefix(f->path))
                *moved = !has_pointer(f->path, pointer, sizeof(pointer));
            return rc;
        }
        }
    }
    return f->real->pMethods->xFileControl(f->real, op, arg);
}

static int sector_size(sqlite3_file *file) {
    CowFile *f = (CowFile *)file;
    return f->kind == MAIN ? BLOCK : f->real->pMethods->xSectorSize(f->real);
}

static int device_characteristics(sqlite3_file *file) {
    CowFile *f = (CowFile *)file;
    /* A logical write changes a slot and its metadata, including on atomic-write media. */
    return f->kind == MAIN ? SQLITE_IOCAP_SUBPAGE_READ : f->real->pMethods->xDeviceCharacteristics(f->real);
}

static int wrapped_sync(sqlite3_file *file, int flags) {
    CowFile *f = (CowFile *)file;
#ifdef CGCOW_TEST_HOOKS
    const char *kind = f->kind == WAL ? "wal-sync" : f->kind == JOURNAL ? "rollback" : NULL;
    if (kind) hook(kind);
#endif
    int rc = f->real->pMethods->xSync(f->real, flags);
#ifdef CGCOW_TEST_HOOKS
    if (kind && rc == SQLITE_OK) hook(kind);
#endif
    if (rc != SQLITE_OK || !f->mirror || f->readonly) return rc;
    /* FULL sync may split a WAL frame at a sector boundary and write
     * the tail just after xSync. Refresh again after that write. */
    f->mirror_after_sync = true;
    return mirror_size(f, false);
}

static const sqlite3_io_methods main_methods = {
    .iVersion = 2, .xClose = wrapped_close, .xRead = main_read, .xWrite = main_write,
    .xTruncate = main_truncate, .xSync = wrapped_sync, .xFileSize = main_size,
    .xLock = lock_file, .xUnlock = unlock_file, .xCheckReservedLock = reserved_lock,
    .xFileControl = file_control, .xSectorSize = sector_size, .xDeviceCharacteristics = device_characteristics,
    .xShmMap = shm_map, .xShmLock = shm_lock, .xShmBarrier = shm_barrier, .xShmUnmap = shm_unmap,
};

typedef enum { PLAIN_FILE, POINTER_FILE, CONTAINER_FILE, BAD_POINTER, UNREADABLE_FILE } Marker;

/* Peek through unix, so xClose defers closing descriptors while SQLite holds
 * process-wide POSIX locks, including for plain databases. */
static Marker read_marker(const char *path, char *container, size_t capacity) {
    sqlite3_filename name = sqlite3_create_filename(path, "", "", 0, NULL);
    sqlite3_file *file = sqlite3_malloc(unix_vfs->szOsFile);
    Marker result = UNREADABLE_FILE;
    if (!name || !file) goto done;
    memset(file, 0, (size_t)unix_vfs->szOsFile);
    int rc = unix_vfs->xOpen(unix_vfs, name, file, SQLITE_OPEN_MAIN_DB | SQLITE_OPEN_READONLY, NULL);
    if (rc == SQLITE_OK) {
        char buf[BLOCK];
        rc = file->pMethods->xRead(file, buf, 16, 0);
        if (rc == SQLITE_OK || rc == SQLITE_IOERR_SHORT_READ) result = PLAIN_FILE;
        if (rc == SQLITE_OK && !memcmp(buf, CONTAINER_MAGIC, 16)) result = CONTAINER_FILE;
        if (rc == SQLITE_OK && !memcmp(buf, POINTER_MAGIC, 16)) {
            result = BAD_POINTER;
            sqlite3_int64 size;
            if (file->pMethods->xFileSize(file, &size) == SQLITE_OK && size == BLOCK &&
                file->pMethods->xRead(file, buf, BLOCK, 0) == SQLITE_OK) {
                char *end = memchr(buf + 16, '\n', BLOCK - 16);
                if (end && buf + BLOCK - end > ID_LEN + 2 && end[ID_LEN + 1] == '\n' &&
                    end[ID_LEN + 2] == '\0') {
                    *end = '\0';
                    end[ID_LEN + 1] = '\0';
                    const char *base = filename(path);
                    size_t prefix_len = (size_t)(base - path);
                    size_t base_len = strlen(base);
                    size_t name_len = (size_t)(end - (buf + 16));
                    const char *id = end + 1;
                    if (name_len == base_len + NAME_SUFFIX_LEN &&
                        !memcmp(buf + 16, base, base_len) &&
                        !memcmp(buf + 16 + base_len, CONTAINER_SUFFIX, sizeof(CONTAINER_SUFFIX) - 1) &&
                        id_valid(id) && !memcmp(end - ID_LEN, id, ID_LEN) &&
                        prefix_len + name_len < capacity) {
                        memcpy(container, path, prefix_len);
                        memcpy(container + prefix_len, buf + 16, name_len + 1);
                        result = POINTER_FILE;
                    }
                }
            }
        }
    } else {
        struct stat st;
        if (lstat(path, &st) && (errno == ENOENT || errno == ENOTDIR)) result = PLAIN_FILE;
    }
    if (file->pMethods) file->pMethods->xClose(file);
done:
    sqlite3_free(file);
    sqlite3_free_filename(name);
    return result;
}

static int full_pathname(sqlite3_vfs *vfs, const char *name, int n, char *out) {
    (void)vfs;
    int rc = unix_vfs->xFullPathname(unix_vfs, name, n, out);
    if (rc != SQLITE_OK && rc != SQLITE_OK_SYMLINK) return rc;
    char container[PATH_MAX];
    switch (read_marker(out, container, sizeof(container))) {
    case UNREADABLE_FILE:
        if (generation_prefix(out)) return refuse("cannot inspect database", out);
        break;
    case BAD_POINTER:
        return refuse("invalid pointer", out);
    case POINTER_FILE:
        if (strlen(container) + 8 >= (size_t)n) return refuse("container path too long", out);
        struct stat st;
        if (lstat(container, &st) || !S_ISREG(st.st_mode)) return refuse("container missing", container);
        strcpy(out, container);
        break;
    default:
        break;
    }
    return rc;
}

static size_t generation_prefix(const char *container) {
    size_t len = strlen(container);
    if (len <= NAME_SUFFIX_LEN) return 0;
    size_t suffix = len - NAME_SUFFIX_LEN;
    if (memcmp(container + suffix, CONTAINER_SUFFIX, sizeof(CONTAINER_SUFFIX) - 1) ||
        !id_valid(container + len - ID_LEN)) return 0;
    return suffix;
}

static bool pointer_path(const char *container, char *pointer, size_t capacity) {
    size_t suffix = generation_prefix(container);
    if (!suffix || suffix >= capacity) return false;
    memcpy(pointer, container, suffix);
    pointer[suffix] = '\0';
    return true;
}

static bool has_pointer(const char *container, char *pointer, size_t capacity) {
    if (!pointer_path(container, pointer, capacity)) return false;
    char target[PATH_MAX];
    return read_marker(pointer, target, sizeof(target)) == POINTER_FILE && !strcmp(container, target);
}

static const char *base_reference(const Header *h, const char *container, char resolved[PATH_MAX]) {
    if (!h->base_is_link) return h->base_path;
    int n = snprintf(resolved, PATH_MAX, "%s.base", container);
    return n >= 0 && n < PATH_MAX ? resolved : NULL;
}

static bool header_valid(const Header *h, const char *path) {
    uint64_t limit = load_size(&h->base_limit);
    uint64_t size = load_size(&h->logical_size);
    const char *base = filename(path);
    size_t n = strlen(base);
    return !memcmp(h->magic, CONTAINER_MAGIC, 16) && h->version == CONTAINER_VERSION &&
           h->block_size == BLOCK && h->bitmap_offset == BLOCK &&
           h->bitmap_bytes == BITMAP_BYTES && h->data_offset == DATA_OFFSET &&
           size <= MAX_SIZE && h->base_size >= sizeof(SQLITE_MAGIC) && h->base_size <= MAX_SIZE &&
           limit <= blocks_for(h->base_size) &&
           (h->base_is_link || (h->base_path[0] == '/' && memchr(h->base_path, 0, sizeof(h->base_path)))) &&
           h->base_is_link <= 1 && id_valid(h->id) &&
           (n < NAME_SUFFIX_LEN ||
            memcmp(base + n - NAME_SUFFIX_LEN, CONTAINER_SUFFIX, sizeof(CONTAINER_SUFFIX) - 1) ||
            !strcmp(base + n - ID_LEN, h->id));
}

static const char *open_main(CowFile *f, const char *path) {
    struct stat opened, current;
    int moved = 0;
    f->mapping = acquire_mapping(path, f->readonly, &f->mapping_fd);
    if (!f->mapping || fstat(f->mapping_fd, &opened) || lstat(path, &current) ||
        opened.st_dev != current.st_dev || opened.st_ino != current.st_ino ||
        f->real->pMethods->xFileControl(f->real, SQLITE_FCNTL_HAS_MOVED, &moved) != SQLITE_OK || moved ||
        opened.st_size < DATA_OFFSET || (uint64_t)(opened.st_size - DATA_OFFSET) > MAX_SIZE)
        return "invalid, missing or replaced container";
#ifdef CGCOW_FAULT_SKIP_MAP_SYNC
    sqlite3_mutex_enter(vfs_mutex);
    void *region = f->mapping->private_header;
    if (!region) {
        region = mmap(NULL, DATA_OFFSET, PROT_READ | PROT_WRITE, MAP_PRIVATE, f->mapping_fd, 0);
        if (region != MAP_FAILED) f->mapping->private_header = region;
    }
    sqlite3_mutex_leave(vfs_mutex);
#else
    int prot = PROT_READ | (f->readonly ? 0 : PROT_WRITE);
    void *region = mmap(NULL, DATA_OFFSET, prot, MAP_SHARED, f->mapping_fd, 0);
#endif
    if (region == MAP_FAILED) return "cannot map container";
    f->header = region;
    if (!memcmp(f->header->magic, CONTAINER_MAGIC, 16) && f->header->version != CONTAINER_VERSION)
        return "unsupported container version; reattach the base";
    if (!header_valid(f->header, path)) return "invalid container header";
    struct stat st;
    char resolved[PATH_MAX];
    const char *base = base_reference(f->header, path, resolved);
    if (!base) return "base path too long";
    f->base_fd = open(base, O_RDONLY | O_CLOEXEC | O_NOFOLLOW | O_NONBLOCK);
    if (f->base_fd < 0) return "base missing or unreadable";
    if (fstat(f->base_fd, &st) || !S_ISREG(st.st_mode) ||
        (uint64_t)st.st_size != f->header->base_size) return "base size changed";
    unsigned char first[32], last[32];
    if (!base_hashes(f->base_fd, f->header->base_size, first, last) ||
        memcmp(first, f->header->first_hash, 32) || memcmp(last, f->header->last_hash, 32))
        return "base hash changed";
    if ((uint64_t)st.st_ino != f->header->base_ino ||
        st.st_mtim.tv_sec != f->header->base_mtime_sec || st.st_mtim.tv_nsec != f->header->base_mtime_nsec)
        return "base identity or modification time changed";
#ifdef CGCOW_TEST_HOOKS
    f->checkpoint_wal = sqlite3_mprintf("%s-wal", path);
    if (!f->checkpoint_wal) return "cannot allocate checkpoint hook path";
#endif
    return NULL;
}

static int mirror_size(CowFile *f, bool wrote) {
    if (!f->mirror || f->readonly) return SQLITE_OK;
    char pointer[PATH_MAX];
    const char *container = sqlite3_filename_database(f->path);
    if (!has_pointer(container, pointer, sizeof(pointer))) {
        sqlite3_free(f->mirror);
        f->mirror = NULL;
        return SQLITE_OK;
    }

    sqlite3_int64 size;
    int rc = f->real->pMethods->xFileSize(f->real, &size);
    if (rc != SQLITE_OK) return rc;
    /* Reopen by name at each refresh. A removed mirror descriptor can
     * keep reporting a positive link count on a 9p mount. */
    int fd = open(f->mirror, O_CREAT | O_WRONLY | O_CLOEXEC | O_NOFOLLOW | O_NONBLOCK, 0600);
    if (fd < 0) return SQLITE_IOERR_WRITE;
    if (!has_pointer(container, pointer, sizeof(pointer))) {
        close(fd);
        sqlite3_free(f->mirror);
        f->mirror = NULL;
        return SQLITE_OK;
    }
    struct stat st;
    time_t now = time(NULL);
    int err = fstat(fd, &st) || !S_ISREG(st.st_mode) || st.st_nlink != 1;
    if (!err && st.st_size != size) err = ftruncate(fd, (off_t)size);
    else if (!err && wrote && st.st_mtim.tv_sec != now) err = futimens(fd, NULL);
    close(fd);
    if (err) return SQLITE_IOERR_WRITE;
    f->mirror_bytes = size;
    f->mirror_second = now;
    return SQLITE_OK;
}

static int sidecar_read(sqlite3_file *file, void *buf, int count, sqlite3_int64 offset) {
    sqlite3_file *real = ((CowFile *)file)->real;
    return real->pMethods->xRead(real, buf, count, offset);
}

#ifdef CGCOW_TEST_HOOKS
enum { WAL_HEADER = 32, WAL_FRAME_HEADER = 24, WAL_MAX_PAGE = 65536 };

static uint32_t wal_be32(const unsigned char *data) {
    return (uint32_t)data[0] << 24 | (uint32_t)data[1] << 16 |
           (uint32_t)data[2] << 8 | data[3];
}

static void wal_checksum(const unsigned char *data, int size, bool big, uint32_t *s1, uint32_t *s2) {
    for (int i = 0; i < size; i += 8) {
        uint32_t a = wal_be32(data + i);
        uint32_t b = wal_be32(data + i + 4);
        *s1 += (big ? a : __builtin_bswap32(a)) + *s2;
        *s2 += (big ? b : __builtin_bswap32(b)) + *s1;
    }
}

/* Shadow records use a big-endian 32-bit frame index followed by raw WAL bytes.
 * Index 0 denotes the 32-byte WAL header. Index N >= 1 denotes the 24-byte
 * frame header (page number, commit size, salts, checksums) and its page.
 * One log belongs to a single cow database and follows its SQLite writer lock. */
static int shadow_append(const char *path, const unsigned char *record, size_t size, bool commit) {
    int fd = open(path, O_APPEND | O_CREAT | O_WRONLY | O_CLOEXEC | O_NOFOLLOW, 0600);
    if (fd < 0) return SQLITE_IOERR_WRITE;
    ssize_t written;
    do {
        written = write(fd, record, size);
    } while (written < 0 && errno == EINTR);
    int rc = written == (ssize_t)size ? SQLITE_OK : SQLITE_IOERR_WRITE;
    if (rc == SQLITE_OK && commit && fsync(fd)) rc = SQLITE_IOERR_FSYNC;
    if (close(fd) && rc == SQLITE_OK) rc = SQLITE_IOERR_CLOSE;
    return rc;
}

static int shadow_frame(sqlite3_file *real, const char *log, const unsigned char *header,
                        uint32_t index, int page_size, bool header_only) {
    unsigned char record[4 + WAL_FRAME_HEADER + WAL_MAX_PAGE];
    unsigned char *frame = record + 4;
    int size = WAL_FRAME_HEADER + page_size;
    sqlite3_int64 start = WAL_HEADER + (sqlite3_int64)(index - 1) * size;
    int rc = real->pMethods->xRead(real, frame, size, start);
    if (rc == SQLITE_IOERR_SHORT_READ && header_only) return SQLITE_OK;
    if (rc != SQLITE_OK) return rc;
    if (memcmp(frame + 8, header + 16, 8)) return SQLITE_OK;

    unsigned char prev[8];
    sqlite3_int64 checksum_offset = index == 1 ? 24 : start - size + 16;
    rc = real->pMethods->xRead(real, prev, sizeof(prev), checksum_offset);
    if (rc != SQLITE_OK) return rc;
    uint32_t s1 = wal_be32(prev), s2 = wal_be32(prev + 4);
    bool big = (header[3] & 1) != 0;
    wal_checksum(frame, 8, big, &s1, &s2);
    wal_checksum(frame + WAL_FRAME_HEADER, page_size, big, &s1, &s2);
    if (s1 != wal_be32(frame + 16) || s2 != wal_be32(frame + 20)) return SQLITE_OK;
    record[0] = (unsigned char)(index >> 24);
    record[1] = (unsigned char)(index >> 16);
    record[2] = (unsigned char)(index >> 8);
    record[3] = (unsigned char)index;
    return shadow_append(log, record, 4 + size, wal_be32(frame + 4) != 0);
}

static int shadow_write(sqlite3_file *real, const char *log, sqlite3_int64 offset, int count) {
    unsigned char record[4 + WAL_HEADER] = {0};
    unsigned char *header = record + 4;
    sqlite3_int64 end = offset + count;
    if (!count || end < WAL_HEADER) return SQLITE_OK;
    int rc = real->pMethods->xRead(real, header, WAL_HEADER, 0);
    if (rc != SQLITE_OK) return rc;
    uint32_t page_size = wal_be32(header + 8);
    if ((wal_be32(header) & ~1u) != 0x377f0682 ||
        page_size < 512 || page_size > WAL_MAX_PAGE || (page_size & (page_size - 1)))
        return SQLITE_IOERR_WRITE;
    if (offset == 0) {
        rc = shadow_append(log, record, sizeof(record), false);
        if (rc != SQLITE_OK) return rc;
    }

    int size = WAL_FRAME_HEADER + (int)page_size;
    sqlite3_int64 start = offset > WAL_HEADER ? offset - WAL_HEADER : 0;
    sqlite3_int64 first = start / size + 1;
    sqlite3_int64 last = (end - WAL_HEADER) / size;
    if (first > UINT32_MAX || last > UINT32_MAX) return SQLITE_IOERR_WRITE;
    /* SQLite rewrites only the frame headers after overwriting spilled pages.
     * Checksum verification distinguishes completed frames from a new header
     * that happens to sit in front of stale page bytes at a reused offset. */
    if (first > last && (end - WAL_HEADER) % size == WAL_FRAME_HEADER)
        return shadow_frame(real, log, header, (uint32_t)first, (int)page_size, true);
    for (sqlite3_int64 i = first; i <= last; ++i) {
        rc = shadow_frame(real, log, header, (uint32_t)i, (int)page_size, false);
        if (rc != SQLITE_OK) return rc;
    }
    return SQLITE_OK;
}
#endif

static bool same_wal_owner(const struct stat *a, const struct stat *b) {
    return a->st_dev == b->st_dev && a->st_ino == b->st_ino && a->st_size == b->st_size &&
           a->st_ctim.tv_sec == b->st_ctim.tv_sec && a->st_ctim.tv_nsec == b->st_ctim.tv_nsec;
}

static bool wal_has_pointer(CowFile *f) {
    const char *container = sqlite3_filename_database(f->path);
    char pointer[PATH_MAX];
    struct stat current, after;
    if (!pointer_path(container, pointer, sizeof(pointer)) || lstat(pointer, &current) ||
        !S_ISREG(current.st_mode) || current.st_size != BLOCK) return false;
    /* Reread the pointer when its identity or change time differs. */
    if (same_wal_owner(&current, &f->wal_owner)) return true;
    if (!has_pointer(container, pointer, sizeof(pointer)) || lstat(pointer, &after) ||
        current.st_dev != after.st_dev || current.st_ino != after.st_ino) return false;
    if (same_wal_owner(&current, &after)) f->wal_owner = after;
    return true;
}

static bool wal_can_write(CowFile *f) {
    CowFile *main = f->wal_main;
    if (main && main->wal_write_state == WAL_WRITE_VERIFIED) return true;
    if (!wal_has_pointer(f)) return false;
    /* Exclusive locking mode bypasses xShmLock. Keep checking each write there. */
    if (main && main->wal_write_state == WAL_WRITE_UNCHECKED)
        main->wal_write_state = WAL_WRITE_VERIFIED;
    return true;
}

static int sidecar_write(sqlite3_file *file, const void *buf, int count, sqlite3_int64 offset) {
    CowFile *f = (CowFile *)file;
    if (f->kind == WAL && !wal_can_write(f)) return SQLITE_READONLY;
    int rc = f->real->pMethods->xWrite(f->real, buf, count, offset);
#ifdef CGCOW_TEST_HOOKS
    if (rc == SQLITE_OK && f->kind == WAL) {
        const char *log = getenv("CGCOW_SHADOW_LOG");
        if (log && *log) rc = shadow_write(f->real, log, offset, count);
    }
#endif
    if (rc != SQLITE_OK || !f->mirror || f->readonly) return rc;
    /* Stock CodeGraph uses NORMAL sync, so many commits do not call xSync.
     * Bound how far its file-size estimate trails an unsynced writer. */
    if (f->mirror_after_sync || offset + count - f->mirror_bytes >= (1 << 20) ||
        time(NULL) != f->mirror_second) {
        f->mirror_after_sync = false;
        return mirror_size(f, true);
    }
    return SQLITE_OK;
}

static int sidecar_truncate(sqlite3_file *file, sqlite3_int64 length) {
    CowFile *f = (CowFile *)file;
    int rc = f->real->pMethods->xTruncate(f->real, length);
#ifdef CGCOW_TEST_HOOKS
    if (rc == SQLITE_OK && f->kind == WAL && length == 0) hook("wal-truncate");
#endif
    return rc == SQLITE_OK ? mirror_size(f, false) : rc;
}

static int sidecar_size(sqlite3_file *file, sqlite3_int64 *size) {
    sqlite3_file *real = ((CowFile *)file)->real;
    return real->pMethods->xFileSize(real, size);
}

static const sqlite3_io_methods sidecar_methods = {
    .iVersion = 1, .xClose = wrapped_close, .xRead = sidecar_read, .xWrite = sidecar_write,
    .xTruncate = sidecar_truncate, .xSync = wrapped_sync, .xFileSize = sidecar_size,
    .xLock = lock_file, .xUnlock = unlock_file, .xCheckReservedLock = reserved_lock,
    .xFileControl = file_control, .xSectorSize = sector_size, .xDeviceCharacteristics = device_characteristics,
};

static int cow_open(sqlite3_vfs *vfs, const char *path, sqlite3_file *file, int flags, int *out) {
    (void)vfs;
    file->pMethods = NULL;
    FileKind kind;
    char pointer[PATH_MAX];
    bool mirrored = false;
    if (path && (flags & SQLITE_OPEN_MAIN_DB)) {
        char mapped[PATH_MAX];
        Marker marker = read_marker(path, mapped, sizeof(mapped));
        if (marker == POINTER_FILE || marker == BAD_POINTER)
            return refuse("invalid or unmapped pointer", path);
        if (marker != CONTAINER_FILE) {
            if (generation_prefix(path)) return refuse("invalid or missing container", path);
            if (marker == PLAIN_FILE && (flags & SQLITE_OPEN_READWRITE)) reap_orphans(path);
            goto plain;
        }
        kind = MAIN;
        flags &= ~SQLITE_OPEN_CREATE;
        flags |= SQLITE_OPEN_NOFOLLOW;
    } else if (path && (flags & (SQLITE_OPEN_WAL | SQLITE_OPEN_MAIN_JOURNAL))) {
        kind = flags & SQLITE_OPEN_WAL ? WAL : JOURNAL;
#ifndef CGCOW_TEST_HOOKS
        if (kind == JOURNAL) goto plain;
#endif
        const char *container = sqlite3_filename_database(path);
        mirrored = has_pointer(container, pointer, sizeof(pointer));
        if (!mirrored && (!generation_prefix(container) ||
            read_marker(container, pointer, sizeof(pointer)) != CONTAINER_FILE)) goto plain;
    } else {
        goto plain;
    }

    CowFile *f = (CowFile *)file;
    *f = (CowFile){
        .real = (sqlite3_file *)(f + 1), .kind = kind, .base_fd = -1, .path = path,
    };
    int opened_flags = flags;
    int rc = unix_vfs->xOpen(unix_vfs, path, f->real, flags, &opened_flags);
    if (rc != SQLITE_OK) {
        if (f->real->pMethods) f->real->pMethods->xClose(f->real);
        return kind == MAIN ? refuse("cannot open container", path) : rc;
    }
    f->readonly = (opened_flags & SQLITE_OPEN_READONLY) != 0;
    if (kind == MAIN) {
        const char *error = open_main(f, path);
        if (error) {
            wrapped_close(file);
            return refuse(error, path);
        }
        f->file.pMethods = &main_methods;
    } else {
        if (kind == WAL) {
            sqlite3_file *main = sqlite3_database_file_object(path);
            if (main && main->pMethods == &main_methods) f->wal_main = (CowFile *)main;
        }
        if (kind == WAL && mirrored) {
            f->mirror = sqlite3_mprintf("%s-wal", pointer);
            rc = f->mirror ? mirror_size(f, false) : SQLITE_NOMEM;
            if (rc != SQLITE_OK) {
                wrapped_close(file);
                return rc;
            }
        }
        f->file.pMethods = &sidecar_methods;
    }
    if (out) *out = opened_flags;
    return SQLITE_OK;
plain:
    return unix_vfs->xOpen(unix_vfs, path, file, flags, out);
}

static int cow_delete(sqlite3_vfs *vfs, const char *path, int sync_dir) {
    (void)vfs;
    int rc = unix_vfs->xDelete(unix_vfs, path, sync_dir);
    size_t len = strlen(path);
    if ((rc != SQLITE_OK && rc != SQLITE_IOERR_DELETE_NOENT) ||
        len < 4 || len >= PATH_MAX || strcmp(path + len - 4, "-wal")) return rc;
    char container[PATH_MAX], pointer[PATH_MAX];
    memcpy(container, path, len - 4);
    container[len - 4] = '\0';
    if (has_pointer(container, pointer, sizeof(pointer))) {
        char *mirror = sqlite3_mprintf("%s-wal", pointer);
        if (!mirror) return SQLITE_NOMEM;
        int mirror_rc = unix_vfs->xDelete(unix_vfs, mirror, sync_dir);
        sqlite3_free(mirror);
        if (mirror_rc != SQLITE_OK && mirror_rc != SQLITE_IOERR_DELETE_NOENT) return mirror_rc;
    }
    return rc;
}

static void json_string(sqlite3_str *str, const char *text) {
    sqlite3_str_appendchar(str, 1, '"');
    for (const unsigned char *p = (const unsigned char *)text; *p; p++) {
        if (*p < 32) sqlite3_str_appendf(str, "\\u%04x", *p);
        else {
            if (*p == '"' || *p == '\\') sqlite3_str_appendchar(str, 1, '\\');
            sqlite3_str_appendchar(str, 1, (char)*p);
        }
    }
    sqlite3_str_appendchar(str, 1, '"');
}

static sqlite3_str *cow_json(const char *container, const Header *h, const char *base) {
    sqlite3_str *str = sqlite3_str_new(NULL);
    sqlite3_str_appendall(str, "{\"mode\":\"cow\",\"container\":");
    json_string(str, filename(container));
    sqlite3_str_appendall(str, ",\"base_path\":");
    json_string(str, base);
    sqlite3_str_appendf(str, ",\"base_ref\":\"%s\",\"logical_size\":%llu",
                        h->base_is_link ? "link" : "path",
                        (unsigned long long)load_size(&h->logical_size));
    return str;
}

static void json_result(sqlite3_context *ctx, sqlite3_str *str) {
    sqlite3_str_appendchar(str, 1, '}');
    char *text = sqlite3_str_finish(str);
    if (text) sqlite3_result_text(ctx, text, -1, sqlite3_free);
    else sqlite3_result_error_nomem(ctx);
}

static const char *path_argument(sqlite3_value *value) {
    const char *path = (const char *)sqlite3_value_text(value);
    return path && path[0] && strlen(path) == (size_t)sqlite3_value_bytes(value) ? path : NULL;
}

static bool absolute_path(const char *name, char *out) {
    if (!name) return false;
    int rc = unix_vfs->xFullPathname(unix_vfs, name, PATH_MAX, out);
    return rc == SQLITE_OK || rc == SQLITE_OK_SYMLINK;
}

static void random_id(char id[ID_LEN + 1]) {
    unsigned char random[ID_LEN / 2];
    sqlite3_randomness(sizeof(random), random);
    const char hex[] = "0123456789abcdef";
    for (size_t i = 0; i < sizeof(random); i++) {
        id[2*i] = hex[random[i] >> 4];
        id[2*i + 1] = hex[random[i] & 15];
    }
    id[ID_LEN] = '\0';
}

static const char *const generation_suffixes[] = {
    "", "-wal", "-shm", "-journal", ".base", ".building", ".pointer", ".retired",
};

static size_t obsolete_generation(const char *name, const char *pointer, const char *current) {
    size_t n = strlen(pointer);
    size_t end = n + NAME_SUFFIX_LEN;
    if (strlen(name) < end || strncmp(name, pointer, n) ||
        (current && !strncmp(name, current, end)) ||
        memcmp(name + n, CONTAINER_SUFFIX, sizeof(CONTAINER_SUFFIX) - 1)) return 0;
    char id[ID_LEN + 1];
    memcpy(id, name + end - ID_LEN, ID_LEN);
    id[ID_LEN] = '\0';
    if (!id_valid(id)) return 0;
    for (size_t i = 0; i < sizeof(generation_suffixes) / sizeof(*generation_suffixes); i++)
        if (!strcmp(name + end, generation_suffixes[i])) return end;
    return 0;
}

/* A retired generation may still have readers with a live WAL or hot journal. */
static int remove_generation(int dir, const char *name, bool mark) {
    char leaf[NAME_MAX + 1];
    size_t len = strlen(name);
    if (len + sizeof(".building") > sizeof(leaf)) return ENAMETOOLONG;
    memcpy(leaf, name, len);
    if (mark) {
        strcpy(leaf + len, ".retired");
        int marker = openat(dir, leaf, O_CREAT | O_EXCL | O_WRONLY | O_CLOEXEC, 0600);
        if (marker >= 0) close(marker);
        else if (errno != EEXIST) return errno;
    }

    sqlite3_mutex_enter(vfs_mutex);
    struct stat st;
    int fd = -1, error = 0;
    bool busy = false;
    if (fstatat(dir, name, &st, AT_SYMLINK_NOFOLLOW) == 0) {
        if (!S_ISREG(st.st_mode)) {
            error = EINVAL;
        } else if (find_mapping(&st)) {
            busy = true;
        } else {
            fd = openat(dir, name, O_RDONLY | O_CLOEXEC | O_NOFOLLOW | O_NONBLOCK);
            if (fd < 0 && errno != ENOENT) error = errno;
            if (fd >= 0 && flock(fd, LOCK_EX | LOCK_NB)) {
                if (errno == EWOULDBLOCK) busy = true;
                else error = errno;
            }
        }
    } else if (errno != ENOENT) {
        error = errno;
    }
    if (!busy && !error) {
        for (size_t i = 0; i < sizeof(generation_suffixes) / sizeof(*generation_suffixes); i++) {
            strcpy(leaf + len, generation_suffixes[i]);
            if (unlinkat(dir, leaf, 0) && errno != ENOENT) {
                error = errno;
                break;
            }
        }
    }
    if (fd >= 0) close(fd);
    sqlite3_mutex_leave(vfs_mutex);
    return error;
}

static void reap_retired(const char *path) {
    if (!generation_prefix(path)) return;
    char retired[PATH_MAX], pointer[PATH_MAX];
    int len = snprintf(retired, sizeof(retired), "%s.retired", path);
    if (len < 0 || (size_t)len >= sizeof(retired) || access(retired, F_OK) ||
        has_pointer(path, pointer, sizeof(pointer))) return;
    const char *name = filename(path);
    if (name == path) return;
    size_t parent = (size_t)(name - path);
    memcpy(retired, path, parent);
    retired[parent] = '\0';
    int dir = open(retired, O_RDONLY | O_DIRECTORY | O_CLOEXEC);
    if (dir < 0) return;
    if (remove_generation(dir, name, false) == 0) fsync(dir);
    close(dir);
}

static int remove_obsolete(DIR *dir, const char *pointer, const char *current) {
    int fd = dirfd(dir);
    int failure = 0;
    bool changed = false;
    for (;;) {
        errno = 0;
        struct dirent *entry = readdir(dir);
        if (!entry) {
            if (errno) failure = errno;
            break;
        }
        size_t end = obsolete_generation(entry->d_name, pointer, current);
        if (end) {
            changed = true;
            char name[NAME_MAX + 1];
            memcpy(name, entry->d_name, end);
            name[end] = '\0';
            int error = remove_generation(fd, name, true);
            if (error) failure = error;
        }
    }
    if (!current && changed && fsync(fd) && !failure) failure = errno;
    return failure;
}

static void reap_orphans(const char *path) {
    const char *leaf = filename(path);
    size_t n = (size_t)(leaf - path);
    if (!n || n >= PATH_MAX) return;
    char directory[PATH_MAX], target[PATH_MAX];
    memcpy(directory, path, n);
    directory[n] = '\0';
    DIR *dir = opendir(directory);
    if (!dir) return;
    int fd = dirfd(dir);
    /* A stock rebuild has removed the pointer. Recheck under the same lock
     * as attach, and leave the newly opened plain database's sidecars alone. */
    if (flock(fd, LOCK_EX | LOCK_NB) == 0 &&
        read_marker(path, target, sizeof(target)) == PLAIN_FILE)
        remove_obsolete(dir, leaf, NULL);
    closedir(dir);
}

static int remove_legacy_sidecars(int fd, const char *pointer) {
    int failure = 0;
    const char *legacy[] = { "-wal", "-shm", "-journal" };
    for (size_t i = 0; i < sizeof(legacy) / sizeof(*legacy); i++) {
        char name[NAME_MAX + 1];
        snprintf(name, sizeof(name), "%s%s", pointer, legacy[i]);
        if (unlinkat(fd, name, 0) && errno != ENOENT) failure = errno;
    }
    return failure;
}

static int legacy_sidecars_have_data(const char *pointer, bool *has_data) {
    *has_data = false;
    const char *const suffixes[] = { "-wal", "-journal" };
    for (size_t i = 0; i < sizeof(suffixes) / sizeof(*suffixes); i++) {
        char sidecar[PATH_MAX];
        int n = snprintf(sidecar, sizeof(sidecar), "%s%s", pointer, suffixes[i]);
        if (n < 0 || (size_t)n >= sizeof(sidecar)) return SQLITE_CANTOPEN;
        struct stat st;
        if (lstat(sidecar, &st)) {
            if (errno != ENOENT) return SQLITE_IOERR_ACCESS;
            continue;
        }
        if (!S_ISREG(st.st_mode)) return SQLITE_CANTOPEN;
        if (st.st_size) *has_data = true;
    }
    return SQLITE_OK;
}

static int recover_previous_db(const char *pointer) {
    bool has_data;
    int rc = legacy_sidecars_have_data(pointer, &has_data);
    if (rc != SQLITE_OK || !has_data) return rc;
    char target[PATH_MAX];
    Marker marker = read_marker(pointer, target, sizeof(target));
    if (marker == POINTER_FILE) return SQLITE_OK;
    if (marker != PLAIN_FILE) return SQLITE_CANTOPEN;

    sqlite3 *old = NULL;
    rc = sqlite3_open_v2(pointer, &old, SQLITE_OPEN_READWRITE | SQLITE_OPEN_NOFOLLOW, "unix");
    /* Read the schema to roll back a hot journal or open the previous WAL. */
    if (rc == SQLITE_OK) rc = sqlite3_exec(old, "PRAGMA schema_version", NULL, NULL, NULL);
    if (rc == SQLITE_OK) rc = sqlite3_wal_checkpoint_v2(old, "main", SQLITE_CHECKPOINT_TRUNCATE, NULL, NULL);
    int close_rc = sqlite3_close(old);
    if (rc != SQLITE_OK) return rc;
    if (close_rc != SQLITE_OK) return close_rc;
    rc = legacy_sidecars_have_data(pointer, &has_data);
    return rc == SQLITE_OK && has_data ? SQLITE_BUSY : rc;
}

static int publish_container(int dir, const char *staging, const char *container) {
    int renamed;
#ifdef CGCOW_TEST_HOOKS
    if (getenv("CGCOW_FAIL_PUBLISH_RENAME")) {
        errno = EINVAL;
        renamed = -1;
    } else
#endif
        renamed = renameat2(dir, staging, dir, container, RENAME_NOREPLACE);
    if (renamed == 0) return 0;
    if (errno != EINVAL && errno != ENOSYS && errno != EOPNOTSUPP) return -1;

    /* Some filesystems accept plain rename but reject RENAME_NOREPLACE.
     * Link publishes the synced inode only if the destination is absent. */
    if (linkat(dir, staging, dir, container, 0)) return -1;
    if (unlinkat(dir, staging, 0) == 0) return 0;
    int error = errno;
    unlinkat(dir, container, 0);
    errno = error;
    return -1;
}

static bool destination_path(const char *name, char *path, char *dir) {
    if (!name) return false;
    const char *leaf = filename(name);
    if (!*leaf || !strcmp(leaf, ".") || !strcmp(leaf, "..")) return false;
    size_t n = (size_t)(leaf - name);
    if (n >= PATH_MAX) return false;
    char input_dir[PATH_MAX];
    if (!n) strcpy(input_dir, ".");
    else {
        memcpy(input_dir, name, n);
        input_dir[n] = '\0';
    }
    if (!realpath(input_dir, dir)) return false;
    int put = snprintf(path, PATH_MAX, "%s%s%s", dir, !strcmp(dir, "/") ? "" : "/", leaf);
    return put >= 0 && put < PATH_MAX;
}

#ifdef CGCOW_FAULT_COPY_BASE
static int copy_base_blocks(int base_fd, int container_fd, const Header *h) {
    uint64_t blocks = blocks_for(h->base_size);
    for (uint64_t i = 0; i < blocks; ++i) {
        unsigned char page[BLOCK] = {0};
        uint64_t offset = i * BLOCK;
        size_t count = h->base_size - offset < BLOCK ? (size_t)(h->base_size - offset) : BLOCK;
        if (pread_all(base_fd, page, count, (off_t)offset) != (ssize_t)count ||
            pwrite_all(container_fd, page, BLOCK, DATA_OFFSET + (off_t)offset)) return -1;
    }
    unsigned char bits[BLOCK];
    memset(bits, 0xff, sizeof(bits));
    uint64_t bytes = (blocks + 7) / 8;
    for (uint64_t i = 0; i < bytes; i += sizeof(bits)) {
        size_t count = bytes - i < sizeof(bits) ? (size_t)(bytes - i) : sizeof(bits);
        if (i + count == bytes && blocks % 8) bits[count - 1] = (uint8_t)((1u << (blocks % 8)) - 1);
        if (pwrite_all(container_fd, bits, count, BLOCK + (off_t)i)) return -1;
    }
    return 0;
}
#endif

static void attach(sqlite3_context *ctx, int argc, sqlite3_value **argv) {
    (void)argc;
    char pointer[PATH_MAX], base[PATH_MAX], directory[PATH_MAX];
    if (!destination_path(path_argument(argv[0]), pointer, directory) ||
        !absolute_path(path_argument(argv[1]), base)) {
        sqlite3_result_error(ctx, "cgcow_attach needs valid database and base paths", -1);
        return;
    }
    if (strlen(pointer) + NAME_SUFFIX_LEN + 8 > (size_t)unix_vfs->mxPathname ||
        strlen(filename(pointer)) + NAME_SUFFIX_LEN + sizeof(".building") > NAME_MAX + 1 ||
        strlen(base) >= sizeof(((Header *)0)->base_path)) {
        sqlite3_result_error(ctx, "cgcow_attach path too long", -1);
        return;
    }
    int base_fd = open(base, O_RDONLY | O_CLOEXEC | O_NOFOLLOW | O_NONBLOCK);
    Header header = {
        .version = CONTAINER_VERSION, .block_size = BLOCK, .bitmap_offset = BLOCK,
        .bitmap_bytes = BITMAP_BYTES, .data_offset = DATA_OFFSET, .created = (uint64_t)time(NULL),
    };
    memcpy(header.magic, CONTAINER_MAGIC, sizeof(header.magic));
    const char *phase = "open SQLite base";
    char *container = NULL, *link_path = NULL, *temp = NULL, *staging = NULL;
    const char *created_path = NULL;
    int container_fd = -1, temp_fd = -1;
    int index_fd = -1;
    DIR *dir = NULL;
    bool linked = false, temp_created = false, published = false;
    struct stat st;
    if (base_fd < 0 || fstat(base_fd, &st) || !S_ISREG(st.st_mode) ||
        st.st_size < (off_t)sizeof(SQLITE_MAGIC) || (uint64_t)st.st_size > MAX_SIZE) goto failed;
    header.base_size = header.logical_size = (uint64_t)st.st_size;
    header.base_limit = blocks_for(header.base_size);
    header.base_ino = (uint64_t)st.st_ino;
    header.base_mtime_sec = st.st_mtim.tv_sec;
    header.base_mtime_nsec = st.st_mtim.tv_nsec;
    errno = 0;
    if (!base_hashes(base_fd, header.base_size, header.first_hash, header.last_hash)) goto failed;
    phase = "unsealed SQLite base";
    if (!base_sealed(base_fd, base)) {
        errno = 0;
        goto failed;
    }
    random_id(header.id);

    phase = "allocate container paths";
    errno = ENOMEM;
    container = sqlite3_mprintf("%s%s%s", pointer, CONTAINER_SUFFIX, header.id);
    if (!container) goto failed;
    link_path = sqlite3_mprintf("%s.base", container);
    temp = sqlite3_mprintf("%s.pointer", container);
    staging = sqlite3_mprintf("%s.building", container);
    if (!link_path || !temp || !staging) goto failed;
    const char *leaf = filename(pointer);
    phase = "open index directory";
    dir = opendir(directory);
    if (!dir) goto failed;
    index_fd = dirfd(dir);
    /* The directory inode survives pointer replacement. Keep other attaches
     * out from staging until the obsolete generations have been retired. */
    phase = "lock index directory";
    if (flock(index_fd, LOCK_EX)) goto failed;
    phase = "check destination";
    struct stat dest;
    if (fstatat(index_fd, leaf, &dest, AT_SYMLINK_NOFOLLOW) == 0) {
        if (S_ISLNK(dest.st_mode)) {
            errno = ELOOP;
            goto failed;
        }
    } else if (errno != ENOENT) {
        goto failed;
    }

    phase = "create container";
    container_fd = openat(index_fd, filename(staging), O_CREAT | O_EXCL | O_RDWR | O_CLOEXEC, 0600);
    if (container_fd < 0) goto failed;
    created_path = staging;
    phase = "link SQLite base";
    if (linkat(AT_FDCWD, base, index_fd, filename(link_path), 0) == 0) {
        linked = true;
        header.base_is_link = 1;
        struct stat actual;
        if (fstatat(index_fd, filename(link_path), &actual, AT_SYMLINK_NOFOLLOW)) goto failed;
        if (actual.st_dev != st.st_dev || actual.st_ino != st.st_ino) {
            errno = ESTALE;
            goto failed;
        }
    } else if (errno != EXDEV) {
        goto failed;
    }
    if (!linked) strcpy(header.base_path, base);
    phase = "write container header";
    if (ftruncate(container_fd, DATA_OFFSET) || pwrite_all(container_fd, &header, sizeof(header), 0) ||
#ifdef CGCOW_FAULT_COPY_BASE
        copy_base_blocks(base_fd, container_fd, &header) ||
#endif
        fsync(container_fd)) goto failed;
    /* No raw descriptor for the container survives publication. Its close
     * could otherwise release a concurrent SQLite connection's POSIX locks. */
    int close_error = close(container_fd);
    container_fd = -1;
    if (close_error) goto failed;
    phase = "publish container";
    if (publish_container(index_fd, filename(staging), filename(container))) goto failed;
    created_path = container;
#ifdef CGCOW_TEST_HOOKS
    if (getenv("CGCOW_PAUSE_ATTACH")) raise(SIGSTOP);
#endif

    phase = "create pointer";
    temp_fd = openat(index_fd, filename(temp), O_CREAT | O_EXCL | O_WRONLY | O_CLOEXEC, 0600);
    if (temp_fd < 0) goto failed;
    temp_created = true;
    char block[BLOCK] = {0};
    snprintf(block, sizeof(block), POINTER_MAGIC "%s\n%s\n", filename(container), header.id);
    phase = "sync pointer and container";
    if (pwrite_all(temp_fd, block, sizeof(block), 0) || fsync(temp_fd) || fsync(dirfd(dir))) goto failed;
    /* A process can die before cleanup, so leave no replayable journal next
     * to the new pointer. */
    phase = "recover previous SQLite database";
    int recovery_rc = recover_previous_db(pointer);
    if (recovery_rc != SQLITE_OK) {
        errno = (recovery_rc == SQLITE_BUSY || recovery_rc == SQLITE_LOCKED) ? EBUSY : EIO;
        goto failed;
    }
    phase = "publish pointer";
    if (renameat(index_fd, filename(temp), index_fd, leaf)) goto failed;
    published = true;
    if (fsync(dirfd(dir))) goto failed;
    hook("attach-published");
    phase = "remove obsolete files";
    int cleanup_error = remove_obsolete(dir, filename(pointer), filename(container));
    if (!cleanup_error) cleanup_error = remove_legacy_sidecars(index_fd, leaf);
    if (cleanup_error) {
        errno = cleanup_error;
        goto failed;
    }
    if (fsync(dirfd(dir))) goto failed;
    json_result(ctx, cow_json(container, &header, linked ? link_path : base));
    goto done;

failed:
    {
        char *error = sqlite3_mprintf("cgcow_attach: %s%s%s%s", phase,
                                     errno ? ": " : "", errno ? strerror(errno) : "",
                                     published ? " (pointer published)" : "");
        if (error) sqlite3_result_error(ctx, error, -1);
        else sqlite3_result_error_nomem(ctx);
        sqlite3_free(error);
    }
    if (!published) {
        if (temp_created) unlinkat(index_fd, filename(temp), 0);
        if (linked) unlinkat(index_fd, filename(link_path), 0);
        if (created_path) unlinkat(index_fd, filename(created_path), 0);
    }
done:
    if (dir) closedir(dir);
    if (base_fd >= 0) close(base_fd);
    if (container_fd >= 0) close(container_fd);
    if (temp_fd >= 0) close(temp_fd);
    sqlite3_free(container);
    sqlite3_free(link_path);
    sqlite3_free(temp);
    sqlite3_free(staging);
}

static void info(sqlite3_context *ctx, int argc, sqlite3_value **argv) {
    (void)argc;
    const char *name = path_argument(argv[0]);
    char path[PATH_MAX], mapped[PATH_MAX];
    if (!absolute_path(name, path)) {
        sqlite3_result_error(ctx, "cgcow_info needs a valid database path", -1);
        return;
    }
    Marker marker = read_marker(path, mapped, sizeof(mapped));
    if (marker == UNREADABLE_FILE || (marker == PLAIN_FILE && generation_prefix(path))) {
        sqlite3_result_error_code(ctx, refuse("cannot inspect database", path));
        return;
    }
    if (marker == BAD_POINTER) {
        sqlite3_result_error_code(ctx, refuse("invalid pointer", path));
        return;
    }
    if (marker == POINTER_FILE) strcpy(path, mapped);
    if (marker == PLAIN_FILE) {
        struct stat st = {0};
        if (stat(path, &st) && errno != ENOENT) {
            sqlite3_result_error_code(ctx, SQLITE_IOERR_FSTAT);
            return;
        }
        sqlite3_str *str = sqlite3_str_new(NULL);
        sqlite3_str_appendf(str, "{\"mode\":\"plain\",\"logical_size\":%lld,\"allocated_bytes\":%lld",
                            (long long)st.st_size, (long long)st.st_blocks * 512);
        json_result(ctx, str);
        return;
    }
    sqlite3_filename sqlite_name = sqlite3_create_filename(path, "", "", 0, NULL);
    sqlite3_file *file = sqlite3_malloc(cow_vfs.szOsFile);
    if (!sqlite_name || !file) {
        sqlite3_result_error_nomem(ctx);
        goto done;
    }
    int rc = cow_open(&cow_vfs, sqlite_name, file, SQLITE_OPEN_MAIN_DB | SQLITE_OPEN_READONLY, NULL);
    if (rc != SQLITE_OK) {
        sqlite3_result_error_code(ctx, rc);
        goto done;
    }
    if (file->pMethods != &main_methods) {
        file->pMethods->xClose(file);
        sqlite3_result_error_code(ctx, refuse("container replaced", path));
        goto done;
    }
    CowFile *f = (CowFile *)file;
    char resolved[PATH_MAX];
    const char *base = base_reference(f->header, path, resolved);
    if (!base) {
        file->pMethods->xClose(file);
        sqlite3_result_error_code(ctx, refuse("base path too long", path));
        goto done;
    }
    sqlite3_str *str = cow_json(path, f->header, base);
    uint64_t bits = 0;
    uint64_t bytes = (blocks_for(load_size(&f->header->logical_size)) + 7) / 8;
    for (uint64_t i = 0; i < bytes; i++)
        bits += __builtin_popcount(__atomic_load_n(&bitmap(f->header)[i], __ATOMIC_RELAXED));
    struct stat st = {0}, wal = {0};
    int fd = f->mapping->readonly_fd >= 0 ? f->mapping->readonly_fd : f->mapping->writable_fd;
    char *wal_path = sqlite3_mprintf("%s-wal", path);
    if (!wal_path || fstat(fd, &st) || (stat(wal_path, &wal) && errno != ENOENT)) {
        sqlite3_free(sqlite3_str_finish(str));
        if (wal_path) sqlite3_result_error_code(ctx, SQLITE_IOERR_FSTAT);
        else sqlite3_result_error_nomem(ctx);
    } else {
        sqlite3_str_appendf(str, ",\"blocks_set\":%llu,\"allocated_bytes\":%lld,\"wal_size\":%lld",
                            (unsigned long long)bits, (long long)st.st_blocks * 512, (long long)wal.st_size);
        json_result(ctx, str);
    }
    sqlite3_free(wal_path);
    file->pMethods->xClose(file);
done:
    sqlite3_free(file);
    sqlite3_free_filename(sqlite_name);
}

__attribute__((visibility("default")))
int sqlite3_cgcow_init(sqlite3 *db, char **error, const sqlite3_api_routines *api) {
    atomic_store_explicit(&sqlite3_api, api, memory_order_relaxed);
    sqlite3_mutex *mutex = sqlite3_mutex_alloc(SQLITE_MUTEX_STATIC_APP1);
    sqlite3_mutex_enter(mutex);
    int rc = SQLITE_OK;
    sqlite3_vfs *registered = sqlite3_vfs_find("cgcow");
    if (registered && registered != &cow_vfs) {
        if (error) *error = sqlite3_mprintf("another cgcow extension is already loaded");
        rc = SQLITE_ERROR;
    } else if (!registered) {
        vfs_mutex = mutex;
        unix_vfs = sqlite3_vfs_find("unix");
        if (unix_vfs) {
            cow_vfs = *unix_vfs;
            cow_vfs.pNext = NULL;
            cow_vfs.zName = "cgcow";
            cow_vfs.szOsFile += sizeof(CowFile);
            cow_vfs.xOpen = cow_open;
            cow_vfs.xFullPathname = full_pathname;
            cow_vfs.xDelete = cow_delete;
            rc = sqlite3_vfs_register(&cow_vfs, 1);
        } else {
            rc = SQLITE_ERROR;
        }
    }
    sqlite3_mutex_leave(mutex);
    if (rc != SQLITE_OK) return rc;
    rc = sqlite3_create_function_v2(db, "cgcow_attach", 2, SQLITE_UTF8 | SQLITE_DIRECTONLY,
                                   NULL, attach, NULL, NULL, NULL);
    if (rc == SQLITE_OK)
        rc = sqlite3_create_function_v2(db, "cgcow_info", 1, SQLITE_UTF8 | SQLITE_DIRECTONLY,
                                       NULL, info, NULL, NULL, NULL);
    /* SQLite must keep the registered VFS mapped if SQL registration ran out of memory. */
    return SQLITE_OK_LOAD_PERMANENTLY;
}
