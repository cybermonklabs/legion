"""Copy the renderer's files from the digest-pinned Playwright OCI layout."""

import json
import os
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
# The NEEDED closure of chrome-headless-shell in the pinned image, less the C library, which the
# test machine's loader supplies: the browser then starts where none of these is installed.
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
        with tarfile.open(output, "w") as archive:
            archive.add(tree, arcname=".", filter=normalize)


def normalize(entry: tarfile.TarInfo) -> tarfile.TarInfo:
    entry.uid = entry.gid = entry.mtime = 0
    entry.uname = entry.gname = ""
    return entry


if __name__ == "__main__":
    extract(Path(sys.argv[1]), Path(sys.argv[2]))
