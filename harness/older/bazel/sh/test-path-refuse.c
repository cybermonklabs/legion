#include <stdio.h>
#include <string.h>

int main(int argc, char **argv) {
  const char *name = argc > 0 ? argv[0] : "tool";
  const char *slash = strrchr(name, '/');
  fprintf(stderr, "%s: declare this tool in the Bazel test's tools attribute\n",
          slash == NULL ? name : slash + 1);
  return 127;
}
