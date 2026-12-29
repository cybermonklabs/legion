"""Bun test targets that run one set of test files as several parts."""

load("//bazel/bun:defs.bzl", "bun_test")

def _part_name(name, index):
    return name if index == 0 else "%s_%d" % (name, index + 1)

def bun_test_parts(name, srcs, parts, **kwargs):
    """One bun_test per part of srcs, named name, then name_2, name_3 and so on.

    Loading fails unless each file of srcs is in exactly one part and every part holds only files
    of srcs.

    Args:
      name: the first part's name.
      srcs: every test file the parts run between them.
      parts: lists of test files, one list per part.
      **kwargs: passed to each bun_test.
    """
    held = {}
    for index, part in enumerate(parts):
        if not part:
            fail("%s: part %d holds no test file" % (_part_name(name, index), index + 1))
        for path in part:
            if path not in srcs:
                fail("%s: part %d holds %s, which is not one of the target's test files" % (_part_name(name, index), index + 1, path))
            held[path] = held.get(path, []) + [_part_name(name, index)]
    for path in srcs:
        names = held.get(path, [])
        if len(names) != 1:
            fail("%s: %s is in %s; each test file is in exactly one part" % (name, path, " and ".join(names) if names else "no part"))
    for index, part in enumerate(parts):
        bun_test(name = _part_name(name, index), srcs = part, **kwargs)
