"""read-versions.py <dir> <commit>: the version that each Go program below dir holds, read from the program's memory image.
The linker ignores an -X of a variable that does not exist, and the build line in the program still names it, so only the
variable's own value shows that a program got its version."""
import os, re, shutil, struct, subprocess, sys, tarfile, tempfile, zipfile
top, commit = sys.argv[1:]
WANT = re.compile(r"(^main\.(buildCommit|version|revision|release|piLegionVersion|piEnvoyVersion)|/internal/buildversion\.(commit|tag)|/internal/app\.(revision|release)|/internal/api\.contractOrder|/provider\.downloadURL)$")
def variables(data):
    if data[:5] != b"\x7fELF\x02" or b"Go build" not in data[:1 << 20] and b"\xff Go buildinf:" not in data: return None
    shoff, = struct.unpack_from("<Q", data, 40); size, count, _ = struct.unpack_from("<HHH", data, 58)
    sections = [struct.unpack_from("<IIQQQQIIQQ", data, shoff + i * size) for i in range(count)]
    def read(address, length):
        for _, kind, _, addr, off, length_, *_ in sections:
            if addr and addr <= address < addr + length_: return b"\0" * length if kind == 8 else data[off + address - addr:off + address - addr + length]
        return b""
    table = [s for s in sections if s[1] == 2]
    if not table: return {}
    _, _, _, _, off, length, link, *_ = table[0]; names = sections[link]; strings = data[names[4]:names[4] + names[5]]; found = {}
    for at in range(off, off + length, 24):
        name, _, _, _, value, _ = struct.unpack_from("<IBBHQQ", data, at); text = strings[name:strings.index(b"\0", name)].decode(errors="replace")
        if WANT.search(text):
            header = read(value, 16)
            if len(header) == 16:
                p, n = struct.unpack("<QQ", header); found[text] = read(p, n).decode(errors="replace") if n and n < 4096 else ""
    return found
rows = []
def program(where, data):
    got = variables(data)
    if got is None: return
    with tempfile.NamedTemporaryFile() as f:
        f.write(data); f.flush(); info = subprocess.run(["go", "version", "-m", f.name], capture_output=True, text=True).stdout
    path = (re.search(r"\tpath\t(\S+)", info) or [None, "?"])[1]; flags = sorted(set(re.findall(r"-X[ =]'?([\w./-]+)=", info)))
    if not re.search(r"cybermonklabs/legion|sjawhar", path + info[:4000]): return
    rows.append((where, path, got, flags))
LARGEST = 400_000_000  # no program of ours is that large, and an image's layer can be
def walk(where, name, path, depth=0):
    with open(path, "rb") as f: head = f.read(600)
    if head[:4] == b"\x7fELF":
        if os.path.getsize(path) <= LARGEST: program(f"{where}/{name}", open(path, "rb").read())
        else: print(f"NOT READ, {os.path.getsize(path)} bytes: {where}/{name}")
        return
    if depth > 4: return
    if head[:2] == b"\x1f\x8b" or head[257:262] == b"ustar":
        try:
            with tarfile.open(path, "r|*") as t:
                for m in t:
                    if m.isfile() and m.size > 100_000: held(f"{where}/{name}" if depth == 0 else where, m.name, t.extractfile(m), depth)
        except tarfile.ReadError as e: print(f"no archive: {where}/{name}: {e}")
    elif head[:2] == b"PK":
        with zipfile.ZipFile(path) as z:
            for m in z.infolist():
                if m.file_size > 100_000: held(where, m.filename, z.open(m), depth)
def held(where, name, stream, depth):
    first = stream.read(600)
    if first[:4] != b"\x7fELF" and first[:2] not in (b"\x1f\x8b", b"PK") and first[257:262] != b"ustar": return
    with tempfile.NamedTemporaryFile(dir=os.path.dirname(os.path.abspath(top))) as f:
        f.write(first); shutil.copyfileobj(stream, f, 1 << 20); f.flush(); walk(where, name, f.name, depth + 1)
for root, _, files in sorted(os.walk(top)):
    for f in sorted(files): walk(os.path.relpath(root, top), f, os.path.join(root, f))
bad = 0
for where, path, got, flags in rows:
    print(f"{where}\n    {path}")
    for name, value in sorted(got.items()): print(f"    {name} = {value!r}")
    for name, value in sorted(got.items()):
        if re.search(r"(ommit|revision)$", name) and value and value != commit: bad += 1; print(f"    OTHER COMMIT: {name} is not {commit}")
    for flag in flags:
        if not got.get(flag): bad += 1; print(f"    NOT SET: the build names {flag}, and the program holds no value for it")
    old = [n for n in list(got) + flags if n.startswith("github.com/sjawhar/envoy") or n.startswith("github.com/sjawhar/legion")]
    if old: bad += 1; print("    OLD PATH:", old)
print(f"{len(rows)} programs, {bad} faults"); sys.exit(1 if bad or not rows else 0)
