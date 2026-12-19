/*
 * insnproc: a QEMU user-mode TCG plugin that counts the guest instructions of each guest process
 * into a file the processes share, so a process outside them reads every process's count while
 * they run (packages/envoy/internal/dispatch/api's counted saves read a Postgres server's this way,
 * //bazel/postgres:server_counted).
 *
 * The plugin's argument counts=<path> names the file (QEMU keeps file= for the plugin's own path).
 * The process QEMU starts claims slot 0; a process the guest forks claims the next slot when the
 * fork returns in the child (clone without CLONE_THREAD, clone3, and on x86_64 fork and vfork), so
 * each slot holds the instructions its process ran since it began. The file is little-endian
 * uint64 words: [0] the next free slot, [1] the slot count, and slot i at word 8 + 2*i the pid and
 * the count. Each translated block adds its instruction count to the slot of the process that runs
 * it as the block starts, exact to the block. The threads of one process share its slot, but
 * clone3's flags are in memory the plugin does not read, so a thread clone3 starts claims a new
 * slot under its process's pid, and the process counts on there: a reader sums the slots of a pid.
 */
#include <fcntl.h>
#include <stdint.h>
#include <stdio.h>
#include <string.h>
#include <sys/mman.h>
#include <unistd.h>

#include <qemu-plugin.h>

QEMU_PLUGIN_EXPORT int qemu_plugin_version = QEMU_PLUGIN_VERSION;

#define SLOTS 8192
#define HEADER_WORDS 8
#define CLONE_THREAD_FLAG 0x00010000ULL

static volatile uint64_t *shared;
static volatile uint64_t *mine;
static uint64_t overflow;

static void claim(void)
{
    uint64_t slot = __atomic_fetch_add(&shared[0], 1, __ATOMIC_SEQ_CST);
    if (slot >= SLOTS) {
        mine = &overflow;
        qemu_plugin_outs("insnproc: out of slots\n");
        return;
    }
    volatile uint64_t *entry = &shared[HEADER_WORDS + 2 * slot];
    entry[1] = 0;
    __atomic_store_n(&entry[0], (uint64_t)getpid(), __ATOMIC_SEQ_CST);
    mine = &entry[1];
}

static void tb_exec(unsigned int vcpu, void *insns)
{
    __atomic_store_n(mine, *mine + (uintptr_t)insns, __ATOMIC_RELAXED);
}

static void tb_trans(qemu_plugin_id_t id, struct qemu_plugin_tb *tb)
{
    qemu_plugin_register_vcpu_tb_exec_cb(tb, tb_exec, QEMU_PLUGIN_CB_NO_REGS,
                                         (void *)(uintptr_t)qemu_plugin_tb_n_insns(tb));
}

/* The last system call each process entered, and its first argument (clone's flags). */
static int64_t last_num = -1;
static uint64_t last_flags;

static void on_syscall(qemu_plugin_id_t id, unsigned int vcpu, int64_t num, uint64_t a1,
                       uint64_t a2, uint64_t a3, uint64_t a4, uint64_t a5, uint64_t a6,
                       uint64_t a7, uint64_t a8)
{
    last_num = num;
    last_flags = a1;
}

static void on_syscall_ret(qemu_plugin_id_t id, unsigned int vcpu, int64_t num, int64_t ret)
{
    if (ret != 0 || num != last_num) {
        return;
    }
#if defined(__x86_64__)
    int forked = num == 57 || num == 58 || num == 435 || (num == 56 && !(last_flags & CLONE_THREAD_FLAG));
#else
    int forked = num == 435 || (num == 220 && !(last_flags & CLONE_THREAD_FLAG));
#endif
    if (forked) {
        claim();
    }
}

QEMU_PLUGIN_EXPORT int qemu_plugin_install(qemu_plugin_id_t id, const qemu_info_t *info,
                                           int argc, char **argv)
{
    const char *path = NULL;
    for (int i = 0; i < argc; i++) {
        if (strncmp(argv[i], "counts=", 7) == 0) {
            path = argv[i] + 7;
        }
    }
    if (path == NULL) {
        fprintf(stderr, "insnproc: no counts=<path>\n");
        return -1;
    }
    size_t size = (HEADER_WORDS + 2 * SLOTS) * sizeof(uint64_t);
    int fd = open(path, O_RDWR | O_CREAT, 0644);
    if (fd < 0 || ftruncate(fd, size) != 0) {
        fprintf(stderr, "insnproc: cannot open %s\n", path);
        return -1;
    }
    shared = mmap(NULL, size, PROT_READ | PROT_WRITE, MAP_SHARED, fd, 0);
    close(fd);
    if (shared == MAP_FAILED) {
        fprintf(stderr, "insnproc: cannot map %s\n", path);
        return -1;
    }
    shared[1] = SLOTS;
    claim();
    qemu_plugin_register_vcpu_tb_trans_cb(id, tb_trans);
    qemu_plugin_register_vcpu_syscall_cb(id, on_syscall);
    qemu_plugin_register_vcpu_syscall_ret_cb(id, on_syscall_ret);
    qemu_plugin_outs("insnproc: installed\n");
    return 0;
}
