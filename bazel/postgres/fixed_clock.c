#define _GNU_SOURCE
#include <dlfcn.h>
#include <stdlib.h>
#include <string.h>
#include <sys/syscall.h>
#include <sys/time.h>
#include <time.h>
#include <unistd.h>

static time_t fixed;
static int initdb;

// Only initdb runs postgres in these two modes. There, the cluster's identifier takes the process id,
// and its login nonce and the password's salt take random bytes.
__attribute__((constructor)) static void read_command(int argc, char **argv) {
  fixed = (time_t)strtoll(getenv("FIXED_CLOCK"), NULL, 10);
  initdb = argc > 1 && (!strcmp(argv[1], "--boot") || !strcmp(argv[1], "--single"));
}

time_t time(time_t *now) {
  if (now) *now = fixed;
  return fixed;
}

int gettimeofday(struct timeval *restrict now, void *restrict zone) {
  (void)zone;
  *now = (struct timeval){fixed, 0};
  return 0;
}

// Timeouts and waits need the monotonic clocks.
int clock_gettime(clockid_t clock, struct timespec *now) {
  if (clock != CLOCK_REALTIME && clock != CLOCK_REALTIME_COARSE)
    return (int)syscall(SYS_clock_gettime, clock, now);
  *now = (struct timespec){fixed, 0};
  return 0;
}

pid_t getpid(void) { return initdb ? 1 : (pid_t)syscall(SYS_getpid); }

int RAND_bytes(unsigned char *bytes, int count) {
  if (initdb) {
    memset(bytes, 1, (size_t)count);
    return 1;
  }
  return ((int (*)(unsigned char *, int))dlsym(RTLD_NEXT, "RAND_bytes"))(bytes, count);
}
