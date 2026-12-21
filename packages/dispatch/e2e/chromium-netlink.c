/* The host's network changes, kept out of the Chromium this library is preloaded into
 * (LD_PRELOAD; e2e/chromium-network.ts builds it and says which browsers take it).
 *
 * Chromium reads the host's addresses and links from a NETLINK_ROUTE socket
 * (net/base/address_tracker_linux.cc) and, at each change it reads, fails every request that waits
 * for a connection with net::ERR_NETWORK_CHANGED. This library refuses Chromium that one socket,
 * with EACCES, so Chromium reads no change; every other socket is made as glibc makes it.
 *
 * The call is made with syscall(2), as e2e/fsync-stall.c makes its calls, so the library takes
 * from glibc only syscall and errno. */
#define _GNU_SOURCE
#include <errno.h>
#include <linux/netlink.h>
#include <sys/socket.h>
#include <sys/syscall.h>
#include <unistd.h>

int socket(int domain, int type, int protocol) {
  if (domain == AF_NETLINK && protocol == NETLINK_ROUTE) {
    errno = EACCES;
    return -1;
  }
  return (int)syscall(SYS_socket, domain, type, protocol);
}
