import hashlib


class DigestMismatch(ValueError):
    def __init__(self, actual):
        super().__init__(actual)
        self.actual = actual


def sha256(source):
    if isinstance(source, bytes):
        return hashlib.sha256(source).hexdigest()
    digest = hashlib.sha256()
    with source.open('rb') as handle:
        while chunk := handle.read(1 << 20):
            digest.update(chunk)
    return digest.hexdigest()


def verify_digest(source, expected):
    actual = sha256(source)
    if actual != expected:
        raise DigestMismatch(actual)
