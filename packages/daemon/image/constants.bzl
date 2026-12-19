"""The worker image's scalars that are no download, each in one place.

A BUILD file loads them; a shell, Go or TypeScript reader reads a value's `NAME = "value"` line.
"""

# The pin of the shared public leak check: the tag of the repository a deployment names in its leak
# check setting, whose leak-check directory holds it. The image carries the pin alone, as
# LEGION_LEAK_CHECK_TAG. The pin is the newest `leak-check-v<n>` tag at the time it is written,
# never a number a spec fixed; packages/daemon/internal/ghroute's ReadsProvenCheckTag holds the
# check `legion gh`'s reads were proven against, which moves with it.
LEAK_CHECK_TAG = "leak-check-v49"

# The Chrome for Testing build the chromium launcher installs on its first real launch, never while
# the image builds: the version and the SHA-256 of chrome-linux64.zip from Google's public Chrome for
# Testing archive. This release carries the Chrome Root Store revision that distrusts the
# compromised emSign root.
CHROMIUM_VERSION = "158.0.8127.107"

CHROMIUM_SHA256 = "6cd5523dce2a8fe69e1578f36602afcee2ddda3d89ca8030abe25d60929353f7"

# The one directory the image installs gh extensions under, which the gh shim links into gh's data
# home (packages/daemon/internal/podsafety's GhExtensionsDir).
GH_EXTENSIONS_DIR = "/opt/legion/gh-extensions"
