#define _GNU_SOURCE
#include <stdlib.h>
#include <sys/syscall.h>
#include <time.h>
#include <unistd.h>

static void wait_while_stalled(void) {
  const char *file = getenv("PG_STALL_FILE");
  if (file == NULL || *file == '\0') return;
  const struct timespec tick = {0, 20 * 1000 * 1000};
  while (access(file, F_OK) == 0) nanosleep(&tick, NULL);
}

int fsync(int fd) {
  wait_while_stalled();
  return (int)syscall(SYS_fsync, fd);
}

int fdatasync(int fd) {
  wait_while_stalled();
  return (int)syscall(SYS_fdatasync, fd);
}
