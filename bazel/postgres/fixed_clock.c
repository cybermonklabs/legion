#define _GNU_SOURCE
#include <dlfcn.h>
#include <fcntl.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/mman.h>
#include <sys/syscall.h>
#include <sys/time.h>
#include <time.h>
#include <unistd.h>

static time_t fixed;
static int initdb;
// Where FIXED_CLOCK_STEP names a file of 8 bytes, the clock reads FIXED_CLOCK plus the microseconds
// the file holds, a little-endian int64. Each process maps the file shared when it starts, and the
// server's processes inherit the map, so a process that writes the file moves the clock of every
// process of the server at once. The clock moves only on such a write.
static const volatile int64_t *step;

// Only initdb runs postgres in these two modes. There, the cluster's identifier takes the process id,
// and its login nonce and the password's salt take random bytes.
__attribute__((constructor)) static void read_command(int argc, char **argv) {
  fixed = (time_t)strtoll(getenv("FIXED_CLOCK"), NULL, 10);
  initdb = argc > 1 && (!strcmp(argv[1], "--boot") || !strcmp(argv[1], "--single"));
  const char *path = getenv("FIXED_CLOCK_STEP");
  if (path && *path) {
    int file = open(path, O_RDONLY | O_CLOEXEC);
    void *map = file < 0 ? MAP_FAILED : mmap(NULL, sizeof(int64_t), PROT_READ, MAP_SHARED, file, 0);
    if (map == MAP_FAILED) {
      perror("fixed_clock: map FIXED_CLOCK_STEP");
      abort();
    }
    close(file);
    step = map;
  }
}

static struct timespec now(void) {
  int64_t past = step ? __atomic_load_n(step, __ATOMIC_ACQUIRE) : 0;
  return (struct timespec){fixed + past / 1000000, (past % 1000000) * 1000};
}

time_t time(time_t *at) {
  time_t seconds = now().tv_sec;
  if (at) *at = seconds;
  return seconds;
}

int gettimeofday(struct timeval *restrict at, void *restrict zone) {
  (void)zone;
  struct timespec read = now();
  *at = (struct timeval){read.tv_sec, read.tv_nsec / 1000};
  return 0;
}

// Timeouts and waits need the monotonic clocks.
int clock_gettime(clockid_t clock, struct timespec *at) {
  if (clock != CLOCK_REALTIME && clock != CLOCK_REALTIME_COARSE)
    return (int)syscall(SYS_clock_gettime, clock, at);
  *at = now();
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
