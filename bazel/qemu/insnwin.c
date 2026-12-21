/*
 * insnwin: a QEMU user-mode TCG plugin that counts the guest instructions each guest thread
 * executes, and reports them between two marks the guest makes
 * (packages/envoy/internal/insncounttest).
 *
 * Each translated block adds its instruction count to its thread's counter when it starts to run
 * (the count is exact to the block: a block left part-way by a fault still counts whole). A mark is
 * a system call the guest makes with number INSNWIN_SYSCALL and first argument INSNWIN_COOKIE; QEMU
 * answers it ENOSYS, as the kernel answers it outside QEMU. Its second argument names the window
 * and its third is 0 at the window's start and 1 at its end, made on the same thread. At the end
 * the plugin writes, through QEMU's log (-d plugin -D <file>):
 *
 *   insnwin: id=<window> vcpu=<thread's vCPU> thread=<that thread's instructions in the window>
 *            all=<every thread's instructions in the window>
 */
#include <inttypes.h>
#include <stdint.h>
#include <stdio.h>
#include <string.h>

#include <qemu-plugin.h>

QEMU_PLUGIN_EXPORT int qemu_plugin_version = QEMU_PLUGIN_VERSION;

#define INSNWIN_SYSCALL 32767
#define INSNWIN_COOKIE 0x5eedULL
#define MAX_VCPUS 65536

static uint64_t counts[MAX_VCPUS];
static unsigned int vcpus;

struct window {
    uint64_t id, thread, all;
    int open;
};
static struct window windows[MAX_VCPUS];

static void tb_exec(unsigned int vcpu, void *insns)
{
    if (vcpu < MAX_VCPUS) {
        __atomic_store_n(&counts[vcpu], counts[vcpu] + (uintptr_t)insns, __ATOMIC_RELAXED);
    }
}

static void tb_trans(qemu_plugin_id_t id, struct qemu_plugin_tb *tb)
{
    qemu_plugin_register_vcpu_tb_exec_cb(tb, tb_exec, QEMU_PLUGIN_CB_NO_REGS,
                                         (void *)(uintptr_t)qemu_plugin_tb_n_insns(tb));
}

static void vcpu_init(qemu_plugin_id_t id, unsigned int vcpu)
{
    unsigned int seen = __atomic_load_n(&vcpus, __ATOMIC_RELAXED);
    while (vcpu + 1 > seen &&
           !__atomic_compare_exchange_n(&vcpus, &seen, vcpu + 1, 0, __ATOMIC_RELAXED, __ATOMIC_RELAXED)) {
    }
}

static uint64_t all_threads(void)
{
    uint64_t sum = 0;
    unsigned int n = __atomic_load_n(&vcpus, __ATOMIC_RELAXED);
    for (unsigned int i = 0; i < n && i < MAX_VCPUS; i++) {
        sum += __atomic_load_n(&counts[i], __ATOMIC_RELAXED);
    }
    return sum;
}

static void on_syscall(qemu_plugin_id_t id, unsigned int vcpu, int64_t num, uint64_t a1,
                       uint64_t a2, uint64_t a3, uint64_t a4, uint64_t a5, uint64_t a6,
                       uint64_t a7, uint64_t a8)
{
    char line[256];
    if (num != INSNWIN_SYSCALL || a1 != INSNWIN_COOKIE || vcpu >= MAX_VCPUS) {
        return;
    }
    uint64_t thread = counts[vcpu];
    uint64_t all = all_threads();
    struct window *w = &windows[vcpu];
    if (a3 == 0) {
        w->id = a2;
        w->thread = thread;
        w->all = all;
        w->open = 1;
        return;
    }
    if (!w->open || w->id != a2) {
        snprintf(line, sizeof(line), "insnwin: id=%" PRIu64 " vcpu=%u end without its start\n", a2, vcpu);
        qemu_plugin_outs(line);
        return;
    }
    w->open = 0;
    snprintf(line, sizeof(line), "insnwin: id=%" PRIu64 " vcpu=%u thread=%" PRIu64 " all=%" PRIu64 "\n",
             a2, vcpu, thread - w->thread, all - w->all);
    qemu_plugin_outs(line);
}

static void at_exit(qemu_plugin_id_t id, void *data)
{
    char line[128];
    snprintf(line, sizeof(line), "insnwin: exit vcpus=%u all=%" PRIu64 "\n", vcpus, all_threads());
    qemu_plugin_outs(line);
}

QEMU_PLUGIN_EXPORT int qemu_plugin_install(qemu_plugin_id_t id, const qemu_info_t *info,
                                           int argc, char **argv)
{
    qemu_plugin_register_vcpu_init_cb(id, vcpu_init);
    qemu_plugin_register_vcpu_tb_trans_cb(id, tb_trans);
    qemu_plugin_register_vcpu_syscall_cb(id, on_syscall);
    qemu_plugin_register_atexit_cb(id, at_exit, NULL);
    qemu_plugin_outs("insnwin: installed\n");
    return 0;
}
