# A reader of .github/ci-images.yaml with no command line, for check-ci-images.test.sh

import-only-ci-images.py holds the bytes of .github/scripts/ci_images.py at commit 612174d98dde5dcf7ccf345e799008694317ca12 of this repository, unchanged.
That reader is a module and nothing else: it defines the reference grammar, the two row kinds, row_tag and recipe_sha256, and it has no build_outputs function and no main block.
So when python3 runs it as a program, with any arguments, it prints nothing and exits 0.

.github/scripts/check-ci-images.test.sh stages this file as the reader that the row step of .github/workflows/ci-image-build.yaml runs.
That step must refuse the empty answer before it writes any output, so that no build or publication starts from it.
The harness also stages the file as the built tree's reader beside a run reader that answers, to show that the row step runs the run's reader.

## How the file was made

The file is what this command printed, run in a clone of this repository that holds that commit:

```sh
git show 612174d98dde5dcf7ccf345e799008694317ca12:.github/scripts/ci_images.py
```

The command exited 0.
The file is 10,544 bytes, and its SHA-256 is 586aefe3adff52a4b2dac5c2be856d9229ea089a2985864f00eba85585fdb53c:

```sh
sha256sum import-only-ci-images.py
```

The file is committed because CI checks out one commit of this repository and no test fetches another.
Do not edit, reformat or lint-fix the file: changed bytes would no longer reproduce this captured reader.
