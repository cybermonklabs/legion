/*
 * openat2-enosys: the ENOSYS profile of the worker image's tar checks, the one profile that the
 * tar stage, the image's gate, the tar-pin report and a check under gVisor all run.
 *
 *   openat2-enosys probe
 *       Calls openat2(AT_FDCWD, ".", O_RDONLY|O_DIRECTORY) directly and prints its answer: a file
 *       descriptor, or -1 and the errno. Exits 0 only for -1 ENOSYS (errno 38), else 1.
 *   openat2-enosys run COMMAND [ARG...]
 *       Sets PR_SET_NO_NEW_PRIVS, installs a seccomp filter that answers openat2 with ENOSYS and
 *       allows every other call, and executes COMMAND. The filter holds for COMMAND and for each
 *       process it starts. Exits 125 when the filter cannot be installed, and 127 when COMMAND
 *       cannot be executed.
 *
 * A Dockerfile RUN takes no --security-opt, so a seccomp profile in JSON cannot reach the build's
 * checks; a process can install the same filter on itself. Build it with
 * `gcc -static -O2 -Wall -Wextra -Werror -o openat2-enosys openat2-enosys.c`.
 */
#include <errno.h>
#include <fcntl.h>
#include <linux/audit.h>
#include <linux/filter.h>
/* The musl toolchain's Linux UAPI headers are 4.19's, older than openat2 (5.6), so they lack
 * linux/openat2.h; this is the kernel's struct open_how where no header gives it. */
#if __has_include(<linux/openat2.h>)
#include <linux/openat2.h>
#else
#include <linux/types.h>
struct open_how {
  __u64 flags;
  __u64 mode;
  __u64 resolve;
};
#endif
#include <linux/seccomp.h>
#include <stddef.h>
#include <stdio.h>
#include <string.h>
#include <sys/prctl.h>
#include <sys/syscall.h>
#include <unistd.h>

/* The filter checks the calling architecture against this one, and the build is linux/amd64. */
#if !defined(__x86_64__)
#error "openat2-enosys filters the x86_64 system call table only"
#endif

/* openat2 is 437 on x86_64; a C library's headers that predate it lack the name. */
#ifndef SYS_openat2
#define SYS_openat2 437
#endif

static int probe(void) {
  struct open_how how = {.flags = O_RDONLY | O_DIRECTORY};
  long fd = syscall(SYS_openat2, AT_FDCWD, ".", &how, sizeof how);
  int error = errno;
  if (fd >= 0) {
    printf("openat2(AT_FDCWD, \".\", O_RDONLY|O_DIRECTORY) = a file descriptor\n");
    close((int)fd);
    return 1;
  }
  printf("openat2(AT_FDCWD, \".\", O_RDONLY|O_DIRECTORY) = -1 errno %d (%s)\n", error,
         strerror(error));
  return error == ENOSYS ? 0 : 1;
}

static int run(char **command) {
  struct sock_filter filter[] = {
      /* A call of another architecture's table could reach openat2 by another number: kill it. */
      BPF_STMT(BPF_LD | BPF_W | BPF_ABS, offsetof(struct seccomp_data, arch)),
      BPF_JUMP(BPF_JMP | BPF_JEQ | BPF_K, AUDIT_ARCH_X86_64, 1, 0),
      BPF_STMT(BPF_RET | BPF_K, SECCOMP_RET_KILL_PROCESS),
      BPF_STMT(BPF_LD | BPF_W | BPF_ABS, offsetof(struct seccomp_data, nr)),
      BPF_JUMP(BPF_JMP | BPF_JEQ | BPF_K, SYS_openat2, 0, 1),
      BPF_STMT(BPF_RET | BPF_K, SECCOMP_RET_ERRNO | ENOSYS),
      BPF_STMT(BPF_RET | BPF_K, SECCOMP_RET_ALLOW),
  };
  struct sock_fprog program = {sizeof filter / sizeof filter[0], filter};
  if (prctl(PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0) != 0) {
    perror("openat2-enosys: prctl(PR_SET_NO_NEW_PRIVS)");
    return 125;
  }
  if (syscall(SYS_seccomp, SECCOMP_SET_MODE_FILTER, 0, &program) != 0) {
    perror("openat2-enosys: seccomp(SECCOMP_SET_MODE_FILTER)");
    return 125;
  }
  execvp(command[0], command);
  fprintf(stderr, "openat2-enosys: cannot execute %s: %s\n", command[0], strerror(errno));
  return 127;
}

int main(int argc, char **argv) {
  if (argc == 2 && strcmp(argv[1], "probe") == 0) return probe();
  if (argc >= 3 && strcmp(argv[1], "run") == 0) return run(argv + 2);
  fprintf(stderr, "usage: openat2-enosys probe | openat2-enosys run COMMAND [ARG...]\n");
  return 2;
}
