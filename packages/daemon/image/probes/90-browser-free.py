# The last check of the image, run as root, so an unreadable root-owned cache cannot hide a browser:
# it reads the completed filesystem and runs no browser. The pinned Linux Chrome ELF exports
# ChromeMain (read with readelf --dyn-syms from 158.0.8127.107's verified archive, 2026-12-07), so
# it scans ELF contents for that symbol, under any path, and refuses browser trees and resources,
# Chrome-holding ZIPs and download caches. Reads are streamed; an unexpected filesystem error fails
# closed.
import os
import stat
import zipfile

entries = elf_bytes = elfs = archives = 0
seen = set()
payloads = {
    "chrome_crashpad_handler", "chrome_sandbox", "libwidevinecdm.so",
    "resources.pak", "chrome_100_percent.pak", "chrome_200_percent.pak",
    "icudtl.dat", "v8_context_snapshot.bin",
}
needle = b"ChromeMain\x00"
tail = len(needle) - 1

def refuse(detail):
    raise SystemExit("browser-free image assertion: " + detail)

def walk_error(error):
    refuse(str(error))

for directory, dirs, files in os.walk("/", followlinks=False, onerror=walk_error):
    if directory == "/":
        dirs[:] = [name for name in dirs if name not in {"proc", "sys", "dev"}]
    for name in dirs + files:
        path = os.path.join(directory, name)
        entries += 1
        parts = path.lower().split("/")
        if (path in {"/opt/chromium", "/usr/lib/chromium"}
                or "chrome-linux64" in parts or "widevinecdm" in parts
                or "ms-playwright" in parts or "legion-chrome-for-testing" in parts
                or "/.agent-browser/browsers" in path
                or "/.cache/puppeteer" in path):
            refuse("browser tree or cache at " + path)
    for name in files:
        path = os.path.join(directory, name)
        info = os.lstat(path)
        if not stat.S_ISREG(info.st_mode):
            continue
        if name in payloads:
            refuse("browser payload at " + path)
        if info.st_nlink > 1:
            if (info.st_dev, info.st_ino) in seen:
                continue
            seen.add((info.st_dev, info.st_ino))
        with open(path, "rb") as source:
            magic = source.read(4)
            if magic == b"\x7fELF":
                elfs += 1
                overlap = b""
                while chunk := source.read(1024 * 1024):
                    elf_bytes += len(chunk)
                    if needle in chunk or needle in overlap + chunk[:tail]:
                        refuse("Chrome ELF payload at " + path)
                    overlap = (overlap + chunk[-tail:])[-tail:]
            elif magic == b"PK\x03\x04":
                source.seek(0)
                # Malformed ZIPs in the Go SDK are fixtures, not usable browser archives.
                try:
                    archive = zipfile.ZipFile(source)
                except zipfile.BadZipFile:
                    continue
                archives += 1
                with archive:
                    if any("chrome-linux64/" in item.filename.lower()
                           or "widevinecdm/" in item.filename.lower()
                           for item in archive.filelist):
                        refuse("Chrome archive at " + path)
print(f"browser-free image assertion: OK; {entries} entries, {elfs} ELF files ({elf_bytes} bytes), {archives} ZIP archives; no Chrome payload or downloaded browser cache")
