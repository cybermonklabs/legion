"""Copy the renderer's files from the digest-pinned Playwright OCI layout."""

import json
import mmap
import os
import struct
import sys
import tarfile
from pathlib import Path, PurePosixPath
from tempfile import TemporaryDirectory

TREES = tuple(map(PurePosixPath, (
    "etc/fonts", "usr/share/fontconfig", "usr/share/fonts", "usr/local/share/fonts",
)))
LIB_DIR = PurePosixPath("usr/lib/x86_64-linux-gnu")
FONT_LIBRARIES = (
    "libfontconfig.so.", "libfreetype.so.", "libharfbuzz.so.", "libgraphite2.so.",
    "libexpat.so.", "libpng16.so.", "libbrotlidec.so.", "libbrotlicommon.so.",
    "libbz2.so.", "libz.so.",
)
# The NEEDED closure of chrome-headless-shell in the pinned image, less the C library (GLIBC), which
# the test machine's loader supplies: the browser then starts where none of these is installed.
# check_closure refuses an image whose closure needs a library beyond this list.
GLIBC = frozenset(("libc.so.6", "libm.so.6", "libdl.so.2", "libpthread.so.0", "ld-linux-x86-64.so.2"))
CHROMIUM_LIBRARIES = (
    "libX11.so.6",
    "libXau.so.6",
    "libXcomposite.so.1",
    "libXdamage.so.1",
    "libXdmcp.so.6",
    "libXext.so.6",
    "libXfixes.so.3",
    "libXi.so.6",
    "libXrandr.so.2",
    "libXrender.so.1",
    "libasound.so.2",
    "libatk-1.0.so.0",
    "libatk-bridge-2.0.so.0",
    "libatspi.so.0",
    "libblkid.so.1",
    "libbsd.so.0",
    "libcap.so.2",
    "libdbus-1.so.3",
    "libdrm.so.2",
    "libexpat.so.1",
    "libffi.so.8",
    "libgbm.so.1",
    "libgcc_s.so.1",
    "libgcrypt.so.20",
    "libgio-2.0.so.0",
    "libglib-2.0.so.0",
    "libgmodule-2.0.so.0",
    "libgobject-2.0.so.0",
    "libgpg-error.so.0",
    "liblz4.so.1",
    "liblzma.so.5",
    "libmd.so.0",
    "libmount.so.1",
    "libnspr4.so",
    "libnss3.so",
    "libnssutil3.so",
    "libpcre2-8.so.0",
    "libplc4.so",
    "libplds4.so",
    "libselinux.so.1",
    "libsystemd.so.0",
    "libudev.so.1",
    "libxcb.so.1",
    "libxkbcommon.so.0",
    "libz.so.1",
    "libzstd.so.1",
)
LIBRARY_PREFIXES = FONT_LIBRARIES + tuple(name + "." for name in CHROMIUM_LIBRARIES)


def selected(path: PurePosixPath) -> bool:
    if path.parts[:1] == ("ms-playwright",):
        return len(path.parts) == 1 or path.parts[1].startswith(
            ("chromium-", "chromium_headless_shell-", "ffmpeg-")
        )
    if path.parent == LIB_DIR:
        return path.name in CHROMIUM_LIBRARIES or path.name.startswith(LIBRARY_PREFIXES)
    return any(path == tree or tree in path.parents for tree in TREES)


def blob(layout: Path, descriptor: dict) -> Path:
    algorithm, digest = descriptor["digest"].split(":", 1)
    return layout / "blobs" / algorithm / digest


def add_layer(layer: Path, tree: Path) -> None:
    with tarfile.open(layer, "r|*") as archive:
        for entry in archive:
            path = PurePosixPath(entry.name)
            if path.name.startswith(".wh."):
                removed = path.parent if path.name == ".wh..wh..opq" else path.with_name(path.name[4:])
                roots = TREES + (PurePosixPath("ms-playwright"), LIB_DIR)
                if selected(removed) or any(removed == root or removed in root.parents for root in roots):
                    raise ValueError(f"image whiteout affects the visual runtime: {path}")
                continue
            if not selected(path):
                continue
            if entry.issym() and entry.linkname.startswith("/"):
                entry.linkname = os.path.relpath(entry.linkname, f"/{path.parent}")
            archive.extract(entry, tree, filter="data")


def needed(path: Path) -> list[str]:
    """The DT_NEEDED names of a 64-bit little-endian ELF file, read from its dynamic segment."""
    with path.open("rb") as file, mmap.mmap(file.fileno(), 0, access=mmap.ACCESS_READ) as data:
        if data[:6] != b"\x7fELF\x02\x01":
            raise ValueError(f"{path} is no 64-bit little-endian ELF file")
        (phoff,) = struct.unpack_from("<Q", data, 0x20)
        phentsize, phnum = struct.unpack_from("<HH", data, 0x36)
        loads, dynamic = [], None
        for index in range(phnum):
            kind, _, offset, vaddr, _, size = struct.unpack_from("<IIQQQQ", data, phoff + index * phentsize)
            if kind == 1:
                loads.append((vaddr, offset, size))
            elif kind == 2:
                dynamic = (offset, size)
        if dynamic is None:
            return []
        entries = []
        for at in range(dynamic[0], dynamic[0] + dynamic[1], 16):
            tag, value = struct.unpack_from("<qQ", data, at)
            if tag == 0:
                break
            entries.append((tag, value))
        strtab = next(value for tag, value in entries if tag == 5)
        base = next(offset + strtab - vaddr for vaddr, offset, size in loads if vaddr <= strtab < vaddr + size)
        names = []
        for tag, value in entries:
            if tag == 1:
                start = base + value
                names.append(data[start:data.find(b"\0", start)].decode())
        return names


def check_closure(tree: Path) -> None:
    """Refuse a library chrome-headless-shell loads, directly or through a listed library, that
    CHROMIUM_LIBRARIES leaves out: the runtime lacks it, so the browser would load the machine's."""
    [shell] = (tree / "ms-playwright").glob(
        "chromium_headless_shell-*/chrome-headless-shell-linux64/chrome-headless-shell"
    )
    root = tree.resolve()
    seen, missing, files = set(), set(), [shell]
    while files:
        for name in needed(files.pop()):
            if name in GLIBC or name in seen:
                continue
            seen.add(name)
            if name not in CHROMIUM_LIBRARIES:
                missing.add(name)
                continue
            library = (tree / LIB_DIR / name).resolve()
            if not library.is_relative_to(root):
                raise ValueError(f"{LIB_DIR / name} resolves outside the visual runtime")
            files.append(library)
    if missing:
        raise ValueError(
            "chrome-headless-shell needs " + ", ".join(sorted(missing))
            + ", which CHROMIUM_LIBRARIES does not list"
        )


def extract(layout: Path, output: Path) -> None:
    [image] = json.loads((layout / "index.json").read_text())["manifests"]
    manifest = json.loads(blob(layout, image).read_text())
    with TemporaryDirectory() as tmp:
        tree = Path(tmp)
        for layer in manifest["layers"]:
            add_layer(blob(layout, layer), tree)
        for required in (
            "etc/fonts/fonts.conf", "etc/fonts/conf.d", "usr/share/fonts",
            "usr/lib/x86_64-linux-gnu/libfontconfig.so.1",
            "usr/lib/x86_64-linux-gnu/libfreetype.so.6",
            *(LIB_DIR / name for name in CHROMIUM_LIBRARIES),
        ):
            if not (tree / required).exists():
                raise ValueError(f"visual runtime is missing {required}")
        for component in ("chromium", "chromium_headless_shell", "ffmpeg"):
            if len(list((tree / "ms-playwright").glob(f"{component}-*"))) != 1:
                raise ValueError(f"expected one pinned {component} in the visual runtime")
        check_closure(tree)
        with tarfile.open(output, "w") as archive:
            archive.add(tree, arcname=".", filter=normalize)


def normalize(entry: tarfile.TarInfo) -> tarfile.TarInfo:
    entry.uid = entry.gid = entry.mtime = 0
    entry.uname = entry.gname = ""
    return entry


if __name__ == "__main__":
    extract(Path(sys.argv[1]), Path(sys.argv[2]))
