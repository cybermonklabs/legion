#!/usr/bin/env bash

declare -A not_compared=(
  [listen_addresses]='where the server listens; each test connects through the DSN its server gives it'
  [unix_socket_directories]='where the server listens on Unix sockets; each test connects over TCP'
  [dynamic_shared_memory_type]='whether dynamic shared memory is a file in the data directory or in /dev/shm'
  [max_wal_size]='how much write-ahead log the server keeps between checkpoints; the memory wrapper lowers it'
  [backtrace_functions]='which functions add a backtrace to the server log'
  [log_checkpoints]='whether the server logs each checkpoint; legion-remote-test turns this off'
  [log_error_verbosity]='how much of each error the server logs'
)

read_server_declaration() {
  local file=$1 out=$2
  local -n declared=$3
  if ! jq -e 'has("init_sql") and has("snapshot") and (.args | type == "array" and all(.[]; type == "string" and (contains("\u0000") | not)))' "$file" >/dev/null; then
    echo "$file does not describe the arguments, init_sql and snapshot of //bazel/postgres:server"
    return 1
  fi
  if ! jq -e '.init_sql == null and .snapshot == null' "$file" >/dev/null; then
    echo "//bazel/postgres:server must start a plain cluster for parity with the sidecar; found $(jq -c '{init_sql, snapshot}' "$file")"
    return 1
  fi
  jq -j '.args[] | ., "\u0000"' "$file" >"$out" || return 1
  mapfile -d '' -t declared <"$out"
}

sidecar_command() {
  local script=$1 out=$2 found status=0 line word name max_connections expected=postgres
  local -n command_args=$3
  local -a words
  local -A seen=()
  found=$(grep -cE '^settings=\(.*\)$' "$script" 2>/dev/null) || status=$?
  if [ "$status" -gt 1 ]; then
    echo "could not read the settings=(...) line from $script"
    return 1
  fi
  if [ "$found" -ne 1 ]; then
    echo "$script holds $found lines settings=(...), not one, which legion-remote-test reads"
    return 1
  fi
  line=$(sed -nE 's/^settings=\((.*)\)$/\1/p' "$script") || return 1
  read -ra words <<<"$line"
  for word in "${words[@]}"; do
    if [[ ! $word =~ ^[A-Za-z_][A-Za-z0-9_.]*=[A-Za-z0-9_.,:/+%-]+$ ]]; then
      echo "$script lists '$word', which legion-remote-test does not take as a <name>=<value> setting"
      return 1
    fi
    name=${word%%=*}
    name=${name,,}
    if [ -n "${seen[$name]+set}" ]; then
      echo "$script names $name twice in its settings=(...) line; PostgreSQL takes the last, and legion-remote-test reads the first max_connections"
      return 1
    fi
    seen[$name]=1
    expected+=" -c $word"
  done
  max_connections=$(sed -nE 's/^settings=\((.* )?max_connections=([0-9]+)[ )].*/\2/p' "$script" | sed -n 1p) || return 1
  if [ -z "$max_connections" ]; then
    echo "$script holds no max_connections=<digits> that legion-remote-test reads from its settings=(...) line, so legion-remote-test stops before it starts a sidecar"
    return 1
  fi
  printf '%s\n' "$expected" >"$out/command.expected"
  status=0
  bash "$script" --command </dev/null >"$out/command.actual" || status=$?
  if [ "$status" != 0 ] || ! cmp -s "$out/command.expected" "$out/command.actual"; then
    printf '%s\n' "$script --command exited $status and did not print exactly its settings=(...) line followed by one newline"
    return 1
  fi
  command_args=(-c "max_connections=$max_connections" -c log_checkpoints=off -c pg_textsearch.compress_segments=off)
  for word in "${words[@]}"; do command_args+=(-c "$word"); done
}

record_initdb() {
  local out=$1 data=$2 samples=$3 cat_tool=$4 name
  shift 4
  [ ! -e "$out/initdb.argv" ] || : >"$out/initdb.again"
  printf '%s\0' "$@" >"$out/initdb.argv"
  "$CAPTURE_ENV" -0 >"$out/initdb.env"
  for name in postgresql.conf pg_hba.conf pg_ident.conf; do
    "$cat_tool" "$samples/$name.sample" >"$data/$name" || return 1
  done
  : >"$data/postgresql.auto.conf"
  printf '18\n' >"$data/PG_VERSION"
}

run_sidecar() {
  local check_samples=false
  if [ "$1" = --check-samples ]; then
    check_samples=true
    shift
  fi
  local layout=$1 out=$2 samples=$3
  shift 3
  mkdir -p "$out" && mkdir "$out/data" || return 1
  local env_tool cat_tool mkdir_tool chmod_tool
  env_tool=$(type -P env) && cat_tool=$(type -P cat) && mkdir_tool=$(type -P mkdir) && chmod_tool=$(type -P chmod) || return 1
  cat >"$out/stubs.sh" <<'SH' || return 1
id() { printf '%s\n' "$SIDECAR_UID"; }
find() { :; }
chown() { :; }
getent() { [[ $* == "passwd $SIDECAR_UID" ]]; }
ls() { [[ $* == /docker-entrypoint-initdb.d/ ]]; }
pg_ctl() { :; }
psql() { :; }
cat() { "$CAPTURE_CAT" "$@"; }
mkdir() {
  [[ $* == '-p /var/run/postgresql' ]] && return 0
  [[ ${!#} == "$SIDECAR_OUT/"* ]] && "$CAPTURE_MKDIR" "$@"
}
chmod() {
  [[ ${!#} == /var/run/postgresql ]] && return 0
  [[ ${!#} == "$SIDECAR_OUT/"* ]] && "$CAPTURE_CHMOD" "$@"
}
postgres() {
  [[ ${1-} == -C && ${2-} == password_encryption ]] || return 1
  shift 2
  local setting password_encryption=scram-sha-256
  for setting in "$@"; do
    case $setting in
      password_encryption=* | -cpassword_encryption=* | --password_encryption=* | --password-encryption=*)
        password_encryption=${setting#*=} ;;
    esac
  done
  printf '%s\n' "$password_encryption"
}
initdb() { record_initdb "$SIDECAR_OUT" "$PGDATA" "$SIDECAR_SAMPLES" "$CAPTURE_CAT" "$@"; }
exec() {
  printf '%s\0' "$@" >"$SIDECAR_OUT/next.argv"
  "$CAPTURE_ENV" -0 >"$SIDECAR_OUT/next.env"
  exit 0
}
SH
  declare -f record_initdb >>"$out/stubs.sh" || return 1
  "${LEGION_TEST_PYTHON:-python3}" - "$check_samples" "$layout" "$out" "$samples" "$BASH" "$env_tool" "$cat_tool" "$mkdir_tool" "$chmod_tool" "$@" <<'PY'
import json
import os
from pathlib import Path, PurePosixPath
import posixpath
import re
import struct
import subprocess
import sys
import tarfile

SAMPLES = ('postgresql.conf.sample', 'pg_hba.conf.sample', 'pg_ident.conf.sample')


def elf_executable(data, machine=None):
    if len(data) < 64 or data[:5] != b'\x7fELF\x02' or data[5] not in (1, 2) or data[6] != 1:
        return False
    order = '<' if data[5] == 1 else '>'
    kind, architecture, version, entry, offset = struct.unpack_from(order + 'HHIQQ', data, 16)
    size, count = struct.unpack_from(order + 'HH', data, 54)
    if (kind not in (2, 3) or architecture not in (62, 183) or version != 1 or not entry
            or (machine is not None and architecture != machine) or size != 56 or offset + size * count > len(data)):
        return False
    for start in range(offset, offset + size * count, size):
        segment, flags, _, address, _, file_size = struct.unpack_from(order + 'IIQQQQ', data, start)
        if segment == 1 and flags & 1 and address <= entry < address + file_size:
            return True
    return False


class Image:
    def __init__(self, layout):
        self.layout = layout
        descriptors = json.loads((layout / 'index.json').read_bytes())['manifests']
        if len(descriptors) != 1:
            raise ValueError(f'{layout} holds no single image manifest')
        descriptor, = descriptors
        manifest = json.loads(self.blob(descriptor).read_bytes())
        metadata = json.loads(self.blob(manifest['config']).read_bytes())
        self.config = metadata['config']
        self.machine = {'amd64': 62, 'arm64': 183}.get(metadata.get('architecture'))
        self.files = {}
        self.archives = []
        if not manifest['layers']:
            raise ValueError(f'{layout} has no image layers')
        for layer in manifest['layers']:
            try:
                archive = tarfile.open(self.blob(layer))
                self.archives.append(archive)
                self.apply(archive)
            except (OSError, tarfile.TarError) as error:
                raise ValueError(f"could not read image layer {layer['digest']}: {error}") from error

    def blob(self, descriptor):
        digest = descriptor['digest']
        if not re.fullmatch(r'sha256:[0-9a-f]{64}', digest):
            raise ValueError(f'invalid image digest: {digest}')
        return self.layout / 'blobs/sha256' / digest[7:]

    def apply(self, archive):
        entries = []
        for member in archive:
            path = posixpath.normpath('/' + member.name.lstrip('/'))
            parent, name = posixpath.split(path)
            if name == '.wh..wh..opq':
                self.remove(parent, descendants_only=True)
            elif name.startswith('.wh.'):
                self.remove(posixpath.join(parent, name[4:]))
            elif path != '/':
                entries.append((path, member))
        directories = {str(parent) for path in self.files for parent in PurePosixPath(path).parents}
        for path, member in entries:
            if not member.isdir() and path in directories:
                self.remove(path)
            record = archive, member
            if member.islnk():
                target = self.resolve(member.linkname)
                if target is not None and target[1].isfile():
                    record = target
            self.files[path] = record

    def remove(self, path, descendants_only=False):
        if not descendants_only:
            self.files.pop(path, None)
        prefix = path.rstrip('/') + '/'
        for name in [name for name in self.files if name.startswith(prefix)]:
            del self.files[name]

    def resolve(self, path, follow_leaf=False):
        for _ in range(40):
            parts = PurePosixPath(posixpath.normpath('/' + path.lstrip('/'))).parts[1:]
            directory = '/'
            for index, part in enumerate(parts):
                directory = posixpath.join(directory, part)
                record = self.files.get(directory)
                if record is None:
                    continue
                _, member = record
                leaf = index == len(parts) - 1
                if member.issym() and (not leaf or follow_leaf):
                    path = posixpath.join(posixpath.dirname(directory), member.linkname, *parts[index + 1:])
                    break
                if not leaf and not member.isdir():
                    return None
            else:
                return self.files.get(directory)
        raise ValueError(f'too many symbolic links while resolving {path}')

    def compare_samples(self, archive_samples):
        expected = {name: (archive_samples / name).read_bytes() for name in SAMPLES}
        found = set()
        errors = []
        for path in sorted(self.files):
            name = posixpath.basename(path)
            if name not in expected:
                continue
            found.add(name)
            record = self.resolve(path, follow_leaf=True)
            if record is None or not record[1].isfile():
                errors.append(f'image sample {path} does not resolve to a regular file')
                continue
            archive, member = record
            if archive.extractfile(member).read() != expected[name]:
                errors.append(f"image sample {path} differs byte for byte from the server archive's {name}")
        if 'postgresql.conf.sample' not in found:
            errors.append('the image holds no postgresql.conf.sample')
        if errors:
            raise ValueError('\n'.join(errors))

    def initdb_samples(self, archive_samples, postgres, out):
        if not (out / 'initdb.env').is_file():
            raise ValueError('the image entrypoint ran no initdb')
        env = dict(item.split('=', 1) for item in fields(out / 'initdb.env'))
        found, data = self.program('initdb', env.get('PATH', ''), follow_leaf=True)
        initdb = self.leaf_target(found)
        if posixpath.dirname(initdb) != posixpath.dirname(postgres):
            raise ValueError(f'the image runs initdb from {initdb}, through the PATH in effect when its entrypoint runs '
                             f'initdb, and postgres from {postgres}: this test reads the samples of one PostgreSQL build')
        if not elf_executable(data, self.machine):
            raise ValueError(f'{initdb} is not an ELF executable')
        share = posixpath.normpath(posixpath.join(posixpath.dirname(initdb), '..', 'share'))
        errors = []
        for name in SAMPLES:
            path = posixpath.join(share, name)
            record = self.resolve(path, follow_leaf=True)
            if record is None or not record[1].isfile():
                errors.append(f'the image holds no {name} at {path}, where its initdb {initdb} reads it')
            elif record[0].extractfile(record[1]).read() != (archive_samples / name).read_bytes():
                errors.append(f"image sample {path}, where its initdb reads it, differs byte for byte from the server archive's {name}")
        if errors:
            raise ValueError('\n'.join(errors))

    def leaf_target(self, path):
        for _ in range(40):
            record = self.resolve(path)
            if record is None or not record[1].issym():
                return path
            path = posixpath.normpath(posixpath.join(posixpath.dirname(path), record[1].linkname))
        raise ValueError(f'too many symbolic links while resolving {path}')

    def program(self, name, path, follow_leaf=False):
        if name.startswith('/'):
            candidates = [name]
        elif '/' in name:
            raise ValueError(f'the image runs {name!r}, a relative path this test does not read')
        else:
            if not path or any(not directory.startswith('/') for directory in path.split(':')):
                raise ValueError(f'the image sets no usable absolute PATH for {name}: {path!r}')
            candidates = [posixpath.join(directory, name) for directory in path.split(':')]
        for candidate in candidates:
            candidate = posixpath.normpath('/' + candidate.lstrip('/'))
            record = self.resolve(candidate, follow_leaf)
            if record is None:
                continue
            archive, member = record
            if not member.isfile():
                raise ValueError(f'the image holds {candidate} as no regular file')
            mode = member.mode & 0o111
            if mode == 0:
                continue
            if mode != 0o111:
                raise ValueError(f'the image holds {candidate} with the mode {member.mode:04o}, which this test does not read')
            return candidate, archive.extractfile(member).read()
        if name.startswith('/'):
            raise ValueError(f'the image runs {name}, which the image does not hold as an executable')
        raise ValueError(f'no directory of the image PATH ({path}) holds an executable {name}')

    def shell(self, script, data, path, copy):
        line = data.split(b'\n', 1)[0][2:].decode().strip(' \t')
        argv = line.split()
        supported = (['/bin/sh'], ['/usr/bin/sh'], ['/bin/bash'], ['/usr/bin/bash'], ['/usr/bin/env', 'bash'])
        if argv not in supported:
            raise ValueError(f'{script} has an unsupported shebang: {line!r}')
        for interpreter in argv:
            _, binary = self.program(interpreter, path, follow_leaf=True)
            if not elf_executable(binary, self.machine):
                raise ValueError(f'{script} requires {interpreter}, which is no ELF executable in the image')
        if argv[-1].endswith('/sh'):
            busybox = os.environ.get('DISPATCH_TEST_BUSYBOX', '')
            if not os.path.isabs(busybox):
                raise ValueError(f'DISPATCH_TEST_BUSYBOX names no busybox, so the POSIX syntax of {script} is unknown')
            parsed = subprocess.run([busybox, 'sh', '-n', str(copy)], stdin=subprocess.DEVNULL,
                                    stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
            if parsed.returncode:
                raise ValueError(f'{script} runs under {line}, and busybox sh -n refuses its syntax:\n'
                                 f'{os.fsdecode(parsed.stdout)}')


def fields(path):
    return os.fsdecode(path.read_bytes()).split('\0')[:-1]


def launch(layout, out, samples, bash, env_tool, cat_tool, mkdir_tool, chmod_tool, sidecar, check_samples):
    image = Image(layout)
    if check_samples:
        image.compare_samples(samples)
        (out / 'samples.checked').touch()
    if any(path.startswith('/docker-entrypoint-initdb.d/') for path in image.files):
        raise ValueError('the image contains initdb scripts this test does not run')
    env = dict(item.split('=', 1) for item in image.config.get('Env', []))
    if 'PGDATA' not in env or not env['PGDATA'].startswith('/'):
        raise ValueError(f"the image sets no absolute PGDATA: {env.get('PGDATA')!r}")
    env.update(PGDATA=str(out / 'data'), POSTGRES_PASSWORD='ci', POSTGRES_INITDB_ARGS='--auth-host=scram-sha-256')
    fixture = dict(SIDECAR_OUT=str(out), SIDECAR_SAMPLES=str(samples), CAPTURE_ENV=env_tool, CAPTURE_CAT=cat_tool,
                   CAPTURE_MKDIR=mkdir_tool, CAPTURE_CHMOD=chmod_tool, BASH_ENV=str(out / 'stubs.sh'))
    command = (image.config.get('Entrypoint') or []) + ['postgres', *sidecar]
    uid = '0'
    for hop in range(8):
        if not command:
            raise ValueError('the image entrypoint runs no program')
        path = env.get('PATH', '')
        name, data = image.program(command[0], path)
        if data.startswith(b'#!'):
            script = out / 'root' / name.lstrip('/')
            script.parent.mkdir(parents=True, exist_ok=True)
            script.write_bytes(data)
            image.shell(name, data, path, script)
            next_argv = out / 'next.argv'
            next_argv.unlink(missing_ok=True)
            result = subprocess.run([bash, str(script), *command[1:]], cwd=out,
                                    env=env | fixture | {'SIDECAR_UID': uid}, stdin=subprocess.DEVNULL,
                                    stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
            if result.returncode or not next_argv.is_file():
                raise ValueError(f'{name} runs no program (exit {result.returncode}):\n{os.fsdecode(result.stdout)}')
            env = dict(item.split('=', 1) for item in fields(out / 'next.env'))
            command = fields(next_argv)
            if command and command[0].startswith(str(out / 'root') + '/'):
                command[0] = command[0].removeprefix(str(out / 'root'))
        elif not elf_executable(data, image.machine):
            raise ValueError(f'{name} is not an ELF executable')
        elif posixpath.basename(name) == 'gosu':
            if len(command) < 3 or command[1] != 'postgres' or uid != '0':
                raise ValueError(f'the image entrypoint gives gosu an unsupported command: {command!r}')
            uid = '999'
            command = command[2:]
            if command[0].startswith(str(out / 'root') + '/'):
                command[0] = command[0].removeprefix(str(out / 'root'))
        else:
            binary = out / 'root' / name.lstrip('/')
            binary.parent.mkdir(parents=True, exist_ok=True)
            binary.write_bytes(data)
            (out / 'postgres.argv').write_bytes(b''.join(os.fsencode(arg) + b'\0' for arg in command[1:]))
            (out / 'postgres.env').write_bytes(b''.join(os.fsencode(f'{key}={value}') + b'\0' for key, value in env.items()))
            if check_samples:
                image.initdb_samples(samples, name, out)
                (out / 'samples.located').touch()
            print(binary)
            return
    raise ValueError('the image entrypoint runs more than eight programs before postgres')


check_samples, layout, out, samples, *args = sys.argv[1:]
try:
    launch(Path(layout), Path(out).resolve(), Path(samples).resolve(), *args[:5], args[5:], check_samples == 'true')
except (OSError, ValueError, KeyError, tarfile.TarError) as error:
    sys.exit(f'{layout}: {error}')
PY
}

postgres_options() {
  local args=$1 label=$2 output=$3 setting
  local -a argv
  mapfile -d '' -t argv <"$args" || return 1
  set -- "${argv[@]}"
  while [ "$#" -gt 0 ]; do
    case $1 in
      -c)
        if [ "$#" -lt 2 ]; then
          echo "$label gives postgres -c with no value"
          return 1
        fi
        setting=$2
        shift ;;
      -c?*) setting=${1#-c} ;;
      --?*=*) setting=${1#--} ;;
      *)
        printf '%s\n' "$label gives postgres the argument ${1@Q}, which this test does not read"
        return 1 ;;
    esac
    if [[ ! $setting =~ ^[A-Za-z_][A-Za-z0-9_.-]*= ]]; then
      printf '%s\n' "$label gives postgres the setting ${setting@Q}, which is no <name>=<value>"
      return 1
    fi
    printf '%s\0' "$setting" >>"$output"
    shift
  done
}

fixture_blob() {
  local directory=$1 input=$2 digest
  digest=$(sha256sum -- "$input") || return 1
  digest=${digest%% *}
  mv -- "$input" "$directory/blobs/sha256/$digest" || return 1
  printf 'sha256:%s\n' "$digest"
}

fixture_layout() {
  local directory=$1 config=$2 tree manifest digest
  local -a layers=()
  shift 2
  mkdir -p "$directory/blobs/sha256"
  for tree in "$@"; do
    if [ ! -f "$tree.layer" ]; then
      tar -cf "$tree.layer" -C "$tree" . || return 1
      digest=$(sha256sum -- "$tree.layer") || return 1
      printf '%s\n' "${digest%% *}" >"$tree.digest" || return 1
    fi
    digest=$(<"$tree.digest") || return 1
    ln -f -- "$tree.layer" "$directory/blobs/sha256/$digest" 2>/dev/null ||
      cp -- "$tree.layer" "$directory/blobs/sha256/$digest" || return 1
    layers+=("sha256:$digest")
  done
  cp -- "$config" "$directory/config.json" || return 1
  config=$(fixture_blob "$directory" "$directory/config.json") || return 1
  jq -n --arg config "$config" '{config: {digest: $config}, layers: [$ARGS.positional[] | {digest: .}]}' \
    --args "${layers[@]}" >"$directory/manifest.json" || return 1
  manifest=$(fixture_blob "$directory" "$directory/manifest.json") || return 1
  jq -n --arg manifest "$manifest" '{manifests: [{digest: $manifest}]}' >"$directory/index.json"
}

fixture_config() {
  local config=$1
  shift
  jq -n '{config: {Entrypoint: ["/usr/local/bin/entry.sh"], Env: ($ARGS.positional + ["PGDATA=/pgdata"])}}' \
    --args "$@" >"$config"
}

fixture_entry() {
  local tree=$1 shebang=$2
  shift 2
  mkdir -p "$tree/usr/local/bin"
  printf '%s\n' "$shebang" "$@" >"$tree/usr/local/bin/entry.sh"
  chmod 755 "$tree/usr/local/bin/entry.sh"
}

fixture_sidecar() {
  local layout=$1 postgres=$2 samples=$3 entry=$4 tree=$1-tree
  shift 4
  mkdir -p "$tree/bin" "$tree/opt/pg/bin" "$tree/opt/pg/share"
  cp -- "$samples/postgresql.conf.sample" "$samples/pg_hba.conf.sample" "$samples/pg_ident.conf.sample" "$tree/opt/pg/share/"
  cp -- "$BASH" "$tree/bin/sh"
  cp -- "$BASH" "$tree/opt/pg/bin/initdb"
  cp -- "$postgres" "$tree/opt/pg/bin/postgres"
  chmod 755 "$tree/bin/sh" "$tree/opt/pg/bin/initdb" "$tree/opt/pg/bin/postgres"
  fixture_entry "$tree" '#!/bin/sh' 'set -eu' 'initdb --username=postgres $POSTGRES_INITDB_ARGS' \
    'printf "\nhost all all all scram-sha-256\n" >>"$PGDATA/pg_hba.conf"' "$entry"
  fixture_config "$tree.json" PATH=/opt/pg/bin:/usr/bin "$@"
  fixture_layout "$layout" "$tree.json" "$tree"
}
