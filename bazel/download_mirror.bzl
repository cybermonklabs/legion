"""The mirrors that a run may name for the downloads of bazel/dispatch_release_sources.bzl."""

_LETTERS_AND_DIGITS = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"

def _only(text, others):
    return all([character in _LETTERS_AND_DIGITS + others for character in text.elems()])

def _is_octet(label):
    return label.isdigit() and (label == "0" or not label.startswith("0")) and int(label) <= 255

def _is_number(label):
    if label.lower().startswith("0x"):
        return all([character in "0123456789abcdef" for character in label.lower()[2:].elems()])
    return label.isdigit()

def _is_host(host):
    labels = host.split(".")
    if _is_number(labels[-1]):
        return len(labels) == 4 and all([_is_octet(label) for label in labels])
    return len(host) <= 253 and all([
        label and len(label) <= 63 and not label.startswith("-") and not label.endswith("-") and _only(label, "-")
        for label in labels
    ])

def _is_port(port):
    return port.isdigit() and not port.startswith("0") and int(port) <= 65535

def _is_path(path):
    return all([segment and _only(segment, "-._~") for segment in path.split("/")[:-1]])

def mirror_base(name, value):
    """The base URL that the variable `name` gives, or "" where it is unset or empty.

    A base is an http:// or https:// URL with a host name or IPv4 address, an optional port, an
    optional path of letters, digits and -._~ between its slashes, and a final /, as http://<host>/.
    Any other value fails, so a mistyped mirror stops the run and does not leave each download to
    the origin, and no value holds a character that curl would read as a glob or an escape.
    """
    if not value:
        return ""
    scheme = "https://" if value.startswith("https://") else "http://"
    authority, slash, path = value.removeprefix(scheme).partition("/")
    host, colon, port = authority.partition(":")
    if (not value.startswith(scheme) or not _is_host(host) or (colon and not _is_port(port)) or
        not slash or not value.endswith("/") or not _is_path(path)):
        fail("%s=%r: give a mirror's base URL: http:// or https://, a host, an optional port and path, and a final /, as http://<host>/" % (name, value))
    return value

def mirrored_urls(base, url):
    """The URLs to ask for the https:// URL `url`, in order: the mirror's copy first where there is a base."""
    if not url.startswith("https://"):
        fail("%r: a mirrored download needs an https:// origin" % url)
    if not base:
        return [url]
    return [base + url.removeprefix("https://"), url]
