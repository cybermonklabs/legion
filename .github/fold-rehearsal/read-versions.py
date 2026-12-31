"""read-versions.py <dir> <commit>: the version that each Go program below dir holds, read from the program's memory image.
The linker ignores an -X of a variable that does not exist, and the build line in the program still names it, so only the
variable's own value shows that a program got its version."""
import gzip, io, json, os, re, struct, subprocess, sys, tarfile, tempfile, zipfile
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
def walk(where, name, data, depth=0):
    if data[:4] == b"\x7fELF": return program(f"{where}/{name}", data)
    if depth > 3: return
    if data[:2] == b"\x1f\x8b": data = gzip.decompress(data)
    if data[257:262] == b"ustar":
        with tarfile.open(fileobj=io.BytesIO(data)) as t:
            for m in t:
                if m.isfile() and m.size > 100_000: walk(f"{where}/{name}" if depth == 0 else where, m.name, t.extractfile(m).read(), depth + 1)
    elif data[:2] == b"PK":
        with zipfile.ZipFile(io.BytesIO(data)) as z:
            for m in z.infolist():
                if m.file_size > 100_000: walk(where, m.filename, z.read(m), depth + 1)
for root, _, files in sorted(os.walk(top)):
    for f in sorted(files): walk(os.path.relpath(root, top), f, open(os.path.join(root, f), "rb").read())
bad = 0
for where, path, got, flags in rows:
    print(f"{where}\n    {path}")
    for name, value in sorted(got.items()): print(f"    {name} = {value!r}")
    for flag in flags:
        if not got.get(flag): bad += 1; print(f"    NOT SET: the build names {flag}, and the program holds no value for it")
    old = [n for n in list(got) + flags if n.startswith("github.com/sjawhar/envoy") or n.startswith("github.com/sjawhar/legion")]
    if old: bad += 1; print("    OLD PATH:", old)
print(f"{len(rows)} programs, {bad} faults"); sys.exit(1 if bad or not rows else 0)
