/** The `/proc/<pid>/stat` a node's own Linux kernel wrote for two sleeping programs, each read
 *  twice, 1 s apart, for the rows of `bounded-subprocess.test.ts` that hand `listedOf` stats a
 *  kernel gave, beside the ones that file's `statText` builds. gVisor's `/proc`, which a Legion
 *  pod and the build cluster's `build` class run on, writes 0 in fields 50 and 51, where a
 *  process's environment starts and ends in its memory, so these were read where no gVisor runs:
 *  in the build Job i8090-browser-r308-stat-sdnh7 of 2026-12-07, whose pod had no
 *  `runtimeClassName`, on Linux `6.18.55+`, in a checkout of `main` at 24c187a8f3ea. Each text
 *  is what `cat` printed of the file, whole, its newline included.
 *
 *  The Job ran `captureCommand`, below, with `bash -c` and printed each read between two `===`
 *  lines, and each program's environment as the bytes `wc -c` counted in its
 *  `/proc/<pid>/environ`. */

/** The command that read these stats, exactly as the Job ran it: its parts, joined by `; `. */
export const captureCommand = [
  "set -u",
  'cap() { echo "=== $1 (pid $2): cat /proc/$2/stat"; cat "/proc/$2/stat"; echo; echo "=== end"; }',
  "uname -r",
  "env -i /bin/sleep 60 & p=$!",
  "sleep 0.5",
  'cap "env -i /bin/sleep 60, first read" $p',
  "sleep 1",
  'cap "env -i /bin/sleep 60, second read" $p',
  'echo "environ bytes of $p: $(wc -c < /proc/$p/environ)"',
  "kill $p",
  "/bin/sleep 60 & q=$!",
  "sleep 0.5",
  'cap "/bin/sleep 60 (ordinary), first read" $q',
  "sleep 1",
  'cap "/bin/sleep 60 (ordinary), second read" $q',
  'echo "environ bytes of $q: $(wc -c < /proc/$q/environ)"',
  "kill $q",
].join("; ");

/** The `env -i /bin/sleep 60`, pid 8006, whose environ held 0 bytes. Both reads are in state
 *  `S`, and both record its environment at one address, 140736857690093, as its start and its
 *  end alike: a loaded program with no environment at all. `listed` is what its stats say of
 *  its parent and its start, fields 4 and 22. */
export const emptyEnvironment = {
  listed: { pid: 8006, ppid: 8003, start: 421_752 },
  first:
    "8006 (sleep) S 8003 1 1 0 -1 4194304 190 0 0 0 0 0 0 0 20 0 1 0 421752 2772992 353 18446744073709551615 100646348763136 100646348777137 140736857683424 0 0 0 0 6 0 1 0 0 17 5 0 0 0 0 0 100646348786640 100646348787864 100646997680128 140736857690079 140736857690093 140736857690093 140736857690093 0\n",
  second:
    "8006 (sleep) S 8003 1 1 0 -1 4194304 190 0 0 0 0 0 0 0 20 0 1 0 421752 2772992 353 18446744073709551615 100646348763136 100646348777137 140736857683424 0 0 0 0 6 0 1 0 0 17 5 0 0 0 0 0 100646348786640 100646348787864 100646997680128 140736857690079 140736857690093 140736857690093 140736857690093 0\n",
};

/** The ordinary `/bin/sleep 60`, pid 8013, whose environ held 2 300 bytes. Both reads are in
 *  state `S`, and both record its environment from 140730520528625 to 140730520530925, 2 300
 *  bytes on. Read beside an empty environ, these are the stats of a loaded program whose
 *  environment, which holds bytes, could not be read. `listed` is what its stats say of its
 *  parent and its start, fields 4 and 22. */
export const ordinary = {
  listed: { pid: 8013, ppid: 8003, start: 421_905 },
  first:
    "8013 (sleep) S 8003 1 1 0 -1 4194304 129 0 0 0 0 0 0 0 20 0 1 0 421905 3211264 431 18446744073709551615 94399146954752 94399146968753 140730520521456 0 0 0 0 6 0 1 0 0 17 1 0 0 0 0 0 94399146978256 94399146979480 94399185629184 140730520528611 140730520528625 140730520528625 140730520530925 0\n",
  second:
    "8013 (sleep) S 8003 1 1 0 -1 4194304 129 0 0 0 0 0 0 0 20 0 1 0 421905 3211264 431 18446744073709551615 94399146954752 94399146968753 140730520521456 0 0 0 0 6 0 1 0 0 17 1 0 0 0 0 0 94399146978256 94399146979480 94399185629184 140730520528611 140730520528625 140730520528625 140730520530925 0\n",
};
