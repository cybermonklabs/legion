import os
import sys

import pyrage

identity, source, target = sys.argv[1:]
key = pyrage.x25519.Identity.from_str(open(identity).read().strip())
data = pyrage.decrypt(open(source, "rb").read(), [key])
fd = os.open(target, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
with os.fdopen(fd, "wb") as out:
    out.write(data)
print("decrypted", len(data))
