#!/bin/sh
# Shared, non-executing parsers for apt-lock.sh, apt-install-locked.sh, image-inputs.sh and the
# apt_archives repository rule (bazel/deb/apt_archives.bzl).
#
# Requests are a flat, deliberately non-YAML format: one `key: value` per line,
# no quoting, expansion, indentation or continuations. Blank lines and # comments
# are allowed. Required scalars: base (image@index digest), distribution (debian or ubuntu),
# suite, snapshot (YYYYMMDDTHHMMSSZ), architectures and packages (space-separated names, each
# optionally `=<version>`). Optional scalars: after (ordered earlier stems), pgdg_suite and
# pgdg_key (`https://www.postgresql.org/media/keys/ACCC4CF8.asc <Dockerfile path>`).
# `files: <repository path> <absolute image path>` may repeat, once per destination.
# PGDG archives have no timestamp; snapshot applies only to the distribution's own archives.
# snapshot.ubuntu.com serves no ports archive, so an Ubuntu request is amd64 alone.
#
# A lock starts with `# apt-lock-v1`, followed by the request fields prefixed
# with `# `, and architecture, index_digest and platform_digest provenance fields.
# PGDG locks also hold pgdg_key_sha256, read from the request's Dockerfile.
# After `# packages`, rows are sorted in the C locale, with six space-separated
# fields: name version architecture sha256 filename url. The filename is APT's cache filename,
# with an epoch written %3a; the URL is the archive's pool file under one of the lock's sources,
# whose name carries no epoch. An empty download closure is valid when the pinned base or earlier
# transactions already supply the request. Versions retain Debian epochs.
#
# A sources.lock starts with `# sources-lock-v1`; each later line that is no comment is a file
# that is no apt package: filename sha256 url, over https, sorted in the C locale.
# No parser evaluates input as shell code.

# The archives a lock's rows may name: snapshot.debian.org's archives at the request's snapshot,
# over HTTP because a slim base has no CA certificates (the signed indexes and the package
# hashes bind the bytes), snapshot.ubuntu.com's at the snapshot, which answers HTTPS alone, and
# PGDG's archive of every version it published.
APT_DEBIAN_SNAPSHOT=http://snapshot.debian.org/archive
APT_UBUNTU_SNAPSHOT=https://snapshot.ubuntu.com/ubuntu
APT_PGDG_ARCHIVE=https://apt-archive.postgresql.org/pub/repos/apt/

apt_die() { printf 'apt lock: %s\n' "$*" >&2; exit 1; }

# apt_metadata request|lock FILE emits validated, canonical key/value lines.
# It reports duplicate and unknown fields instead of retaining a last value.
apt_metadata() {
  APT_PARSE_MODE=$1 APT_PARSE_FILE=$2 awk '
    function bad(message) {
      print ENVIRON["APT_PARSE_FILE"] ":" NR ": " message > "/dev/stderr"
      failed = 1
    }
    function digest(s) { return s ~ /^sha256:[0-9a-f]+$/ && length(s) == 71 }
    function hex(s) { return s ~ /^[0-9a-f]+$/ && length(s) == 64 }
    function path(s) {
      return s ~ /^[A-Za-z0-9_.\/-]+$/ && s !~ /(^|\/)\.\.?(\/|$)/ && s !~ /\/\//
    }
    function words(value, kind,    n,a,i,k,name) {
      n = split(value,a," ")
      for (i=1; i<=n; i++) {
        name = a[i]
        if (kind == "package") sub(/=.*/,"",name)
        k = kind SUBSEP name
        if (k in word_seen) bad("duplicate " kind " " name)
        word_seen[k] = 1
        if (kind == "architecture" && a[i] != "amd64" && a[i] != "arm64") bad("unsupported architecture " a[i])
        if (kind == "package" && a[i] !~ /^[a-z0-9][a-z0-9+.-]*(=([0-9]+:)?[0-9][A-Za-z0-9.+:~-]*)?$/) bad("invalid package " a[i])
        if (kind == "after" && a[i] !~ /^[a-z0-9][a-z0-9-]*$/) bad("invalid earlier stem " a[i])
      }
    }
    BEGIN {
      mode = ENVIRON["APT_PARSE_MODE"]
      required = "base distribution suite snapshot architectures packages"
      allowed = " " required " after files pgdg_suite pgdg_key "
      if (mode == "lock") allowed = allowed "architecture index_digest platform_digest pgdg_key_sha256 "
    }
    {
      text = $0
      if (mode == "lock") {
        if (NR == 1) {
          if (text != "# apt-lock-v1") bad("expected # apt-lock-v1")
          next
        }
        if (text == "# packages") { boundary++; body = 1; next }
        if (body) {
          if (text ~ /^#/) bad("header after package rows")
          next
        }
        if (text !~ /^# /) { bad("expected a lock header field"); next }
        text = substr(text,3)
      } else if (text ~ /^#/ || text ~ /^[ \t]*$/) next
      if (text !~ /^[a-z_][a-z0-9_]*: [^ \t]/ || text ~ /[\r\t]/ || text ~ / $/) {
        bad("expected key: value without tabs or trailing spaces"); next
      }
      key = text; sub(/:.*/,"",key)
      value = substr(text,length(key)+3)
      if (index(allowed," " key " ") == 0) { bad("unknown field " key); next }
      if (key != "files" && count[key]++) { bad("duplicate field " key); next }
      values[key] = value
      if (key == "base") {
        n = split(value,a,"@")
        if (n != 2 || a[1] !~ /^[a-z0-9][a-z0-9.\/:_-]*$/ || !digest(a[2])) bad("base must name image@sha256:<64 lowercase hex>")
      } else if (key == "distribution") {
        if (value != "debian" && value != "ubuntu") bad("distribution must be debian or ubuntu")
      } else if (key == "suite") {
        if (value !~ /^[a-z][a-z0-9-]*$/) bad("invalid suite")
      } else if (key == "snapshot") {
        if (value !~ /^[0-9]+T[0-9]+Z$/ || length(value) != 16 || substr(value,9,1) != "T" || substr(value,16,1) != "Z") bad("snapshot must be YYYYMMDDTHHMMSSZ")
      } else if (key == "architectures") words(value,"architecture")
      else if (key == "packages") words(value,"package")
      else if (key == "after") words(value,"after")
      else if (key == "files") {
        n = split(value,a," ")
        if (n != 2 || !path(a[1]) || substr(a[1],1,1) == "/" || !path(a[2]) || substr(a[2],1,1) != "/") bad("files needs a repository path and an absolute image path")
        if (a[2] in destinations) bad("duplicate files destination " a[2])
        destinations[a[2]] = 1
      } else if (key == "pgdg_key") {
        n = split(value,a," ")
        if (n != 2 || a[1] != "https://www.postgresql.org/media/keys/ACCC4CF8.asc" || !path(a[2]) || substr(a[2],1,1) == "/") bad("pgdg_key needs the PostgreSQL key URL and its pin Dockerfile")
      } else if (key == "architecture") {
        if (value != "amd64" && value != "arm64") bad("unsupported actual architecture")
      } else if (key == "index_digest" || key == "platform_digest") {
        if (!digest(value)) bad("invalid " key)
      } else if (key == "pgdg_key_sha256" && !hex(value)) bad("invalid PGDG key SHA256")
      lines[++total] = key ": " value
    }
    END {
      n = split(required,a," ")
      for (i=1; i<=n; i++) if (!(a[i] in values)) bad("missing required field " a[i])
      if (values["distribution"] == "ubuntu" && index(" " values["architectures"] " "," arm64 ")) bad("snapshot.ubuntu.com serves no arm64 archive; an Ubuntu request names amd64 alone")
      if (("pgdg_suite" in values) != ("pgdg_key" in values)) bad("pgdg_suite and pgdg_key must appear together")
      if (("pgdg_suite" in values) && values["pgdg_suite"] != values["suite"] "-pgdg-archive") bad("PGDG suite must be <suite>-pgdg-archive, not a timestamp")
      if (mode == "lock") {
        if (NR == 0) bad("empty lock")
        if (boundary != 1) bad("expected one # packages boundary")
        n = split("architecture index_digest platform_digest",a," ")
        for (i=1; i<=n; i++) if (!(a[i] in values)) bad("missing provenance field " a[i])
        if (index(" " values["architectures"] " "," " values["architecture"] " ") == 0) bad("actual architecture is not requested")
        if (values["base"] !~ ("@" values["index_digest"] "$")) bad("index digest disagrees with base")
        if (("pgdg_suite" in values) != ("pgdg_key_sha256" in values)) bad("PGDG lock needs exactly one pgdg_key_sha256")
      }
      if (failed) exit 1
      for (i=1; i<=total; i++) print lines[i]
    }
  ' < "$2"
}

# apt_value KEY reads the value of KEY from apt_metadata's lines on standard input.
apt_value() {
  APT_FIELD=$1 awk '
    index($0,ENVIRON["APT_FIELD"] ": ") == 1 { print substr($0,length(ENVIRON["APT_FIELD"])+3) }
  '
}

apt_field() { apt_value "$2" < "$1"; }

apt_digest_ok() {
  printf '%s\n' "$1" | awk '/^sha256:[0-9a-f]+$/ && length($0) == 71 { ok=1 } END { exit !ok }'
}

apt_stem_ok() {
  case $1 in ''|*[!a-z0-9-]*|-*) return 1 ;; esac
}

# apt_source_bases DISTRIBUTION SNAPSHOT PGDG_SUITE prints, one a line, the URL every package of
# those sources starts with.
apt_source_bases() {
  case $1 in
    debian) printf '%s/debian/%s/\n%s/debian-security/%s/\n' "$APT_DEBIAN_SNAPSHOT" "$2" "$APT_DEBIAN_SNAPSHOT" "$2" ;;
    ubuntu) printf '%s/%s/\n' "$APT_UBUNTU_SNAPSHOT" "$2" ;;
    *) apt_die "no snapshot sources for distribution $1" ;;
  esac
  if [ -n "$3" ]; then printf '%s\n' "$APT_PGDG_ARCHIVE"; fi
}

# apt_sources_list DISTRIBUTION SUITE SNAPSHOT PGDG_SUITE KEY_FILE prints the source lines of a
# request: the distribution's pockets at the snapshot, and PGDG's archive suite signed by the
# checked key where the request names one. Signed Release/Packages and package hashes remain
# mandatory over either scheme.
apt_sources_list() {
  case $1 in
    debian)
      printf 'deb [check-valid-until=no] %s/debian/%s/ %s main\n' "$APT_DEBIAN_SNAPSHOT" "$3" "$2"
      printf 'deb [check-valid-until=no] %s/debian/%s/ %s-updates main\n' "$APT_DEBIAN_SNAPSHOT" "$3" "$2"
      printf 'deb [check-valid-until=no] %s/debian-security/%s/ %s-security main\n' "$APT_DEBIAN_SNAPSHOT" "$3" "$2"
      ;;
    ubuntu)
      for pocket in "$2" "$2-updates" "$2-security"; do
        printf 'deb [check-valid-until=no] %s/%s/ %s main restricted universe multiverse\n' "$APT_UBUNTU_SNAPSHOT" "$3" "$pocket"
      done
      ;;
    *) apt_die "no snapshot sources for distribution $1" ;;
  esac
  if [ -n "$4" ]; then
    printf 'deb [signed-by=%s] %s %s main\n' "$5" "$APT_PGDG_ARCHIVE" "$4"
  fi
}

# Validate the lock body independently of I/O, so captured real output can drive tests.
# apt_lock_rows LOCK ARCH prints its rows, each held to its own identity and to the lock's sources.
apt_lock_rows() (
  metadata=$(apt_metadata lock "$1") || exit 1
  bases=$(apt_source_bases \
    "$(printf '%s\n' "$metadata" | apt_value distribution)" \
    "$(printf '%s\n' "$metadata" | apt_value snapshot)" \
    "$(printf '%s\n' "$metadata" | apt_value pgdg_suite)") || exit 1
  APT_ROWS_FILE=$1 APT_ROWS_ARCH=$2 APT_ROWS_BASES=$bases awk '
    function bad(message) {
      print ENVIRON["APT_ROWS_FILE"] ":" NR ": " message > "/dev/stderr"; failed=1
    }
    function decode(s,    out,i,c,h) {
      out = ""
      for (i=1; i<=length(s); i++) {
        c = substr(s,i,1)
        h = tolower(substr(s,i+1,2))
        if (c == "%" && h ~ /^[0-9a-f][0-9a-f]$/) {
          c = sprintf("%c", (index(HEX,substr(h,1,1))-1)*16 + index(HEX,substr(h,2,1))-1)
          i += 2
        }
        out = out c
      }
      return out
    }
    BEGIN { HEX = "0123456789abcdef"; nbases = split(ENVIRON["APT_ROWS_BASES"],bases,"\n") }
    /^# packages$/ { body=1; next }
    !body { next }
    {
      if (NF != 6 || $0 != $1 " " $2 " " $3 " " $4 " " $5 " " $6) { bad("expected six single-space-separated package fields"); next }
      if ($1 !~ /^[a-z0-9][a-z0-9+.-]*$/) bad("invalid package name")
      if ($2 !~ /^([0-9]+:)?[0-9][A-Za-z0-9.+:~-]*$/) bad("invalid Debian version")
      if ($3 != ENVIRON["APT_ROWS_ARCH"] && $3 != "all") bad("package architecture disagrees with lock")
      if ($4 !~ /^[0-9a-f]+$/ || length($4) != 64) bad("invalid package SHA256")
      if ($5 !~ /^[A-Za-z0-9][A-Za-z0-9+.%:~_-]*\.deb$/) bad("invalid package filename")
      cached = $2; gsub(/:/,"%3a",cached)
      if ($5 != $1 "_" cached "_" $3 ".deb") bad("file name disagrees with the row")
      if ($6 !~ /^https?:\/\/[A-Za-z0-9._~%+\/-]+\.deb$/) bad("invalid package URL")
      within = 0
      for (i=1; i<=nbases; i++) if (bases[i] != "" && index($6,bases[i]) == 1) within = 1
      if (!within) bad("URL is outside the lock'"'"'s sources")
      else {
        pool = $6; sub(/^.*\//,"",pool)
        plain = $2; sub(/^[0-9]+:/,"",plain)
        if (decode(pool) != $1 "_" plain "_" $3 ".deb") bad("URL disagrees with the row")
      }
      if (names[$1 ":" $3]++) bad("duplicate package " $1 ":" $3)
      if (files[$5]++) bad("duplicate filename " $5)
      if (previous != "" && $0 <= previous) bad("package rows are not sorted uniquely in the C locale")
      previous=$0
      print
    }
    END { if (failed) exit 1 }
  ' < "$1"
)

# APT prints its cache filename with the full version, including an escaped epoch.
# The subsequent authenticated apt-cache record must confirm all three fields.
# The print-uris checksum is optional; package identity uses the authenticated SHA256.
# Each row prints: name version arch filename url.
apt_uri_rows() {
  APT_URIS_FILE=$1 awk '
    function bad(message) { print ENVIRON["APT_URIS_FILE"] ":" NR ": " message > "/dev/stderr"; failed=1 }
    BEGIN { quote=sprintf("%c",39) }
    /^#/ { next }
    substr($0,1,1) == quote {
      if ((NF != 3 && NF != 4) || substr($1,length($1),1) != quote || $3 !~ /^[0-9]+$/) { bad("malformed print-uris row"); next }
      uri=substr($1,2,length($1)-2)
      if (uri !~ /^https?:\/\//) { bad("unexpected package URI"); next }
      file=$2
      if (file !~ /^[A-Za-z0-9][A-Za-z0-9+.%:~_-]*\.deb$/) { bad("invalid cache filename"); next }
      n=split(file,a,"_")
      if (n != 3) { bad("package filename needs name_version_arch.deb"); next }
      version=a[2]
      gsub(/%3[aA]/,":",version); gsub(/%2[bB]/,"+",version); gsub(/%7[eE]/,"~",version)
      arch=a[3]; sub(/\.deb$/,"",arch)
      if (seen[file]++) { bad("duplicate download filename " file); next }
      print a[1],version,arch,file,uri
    }
    END { if (failed) exit 1 }
  ' < "$1"
}

# apt_package_record FILE NAME VERSION ARCH reads Debian control stanzas, not the
# print-uris checksum (which may be MD5), and prints the record's SHA256 and pool Filename.
# Installed status records are not indexes.
apt_package_record() {
  APT_PACKAGE=$2 APT_VERSION=$3 APT_ARCH=$4 APT_RECORD_FILE=$1 awk '
    function bad(message) { print ENVIRON["APT_RECORD_FILE"] ": " message > "/dev/stderr"; failed=1 }
    function flush() {
      if (v["Package"] == ENVIRON["APT_PACKAGE"] && v["Version"] == ENVIRON["APT_VERSION"] && v["Architecture"] == ENVIRON["APT_ARCH"] && !("Status" in v)) {
        matched++
        if (v["SHA256"] !~ /^[0-9a-f]+$/ || length(v["SHA256"]) != 64) bad("authenticated package record has no valid SHA256")
        if (v["Filename"] !~ /^[A-Za-z0-9][A-Za-z0-9+.~_\/-]*\.deb$/) bad("authenticated package record has no Filename")
        if (answer != "" && (answer != v["SHA256"] || filename != v["Filename"])) bad("conflicting records for the exact package version")
        answer=v["SHA256"]; filename=v["Filename"]
      }
      for (key in v) delete v[key]
      for (key in count) delete count[key]
    }
    /^#/ { next }
    /^[ \t]*$/ { flush(); next }
    /^[^ \t]/ {
      colon=index($0,":")
      if (!colon) { bad("malformed control field"); next }
      field=substr($0,1,colon-1)
      value=substr($0,colon+1); sub(/^ /,"",value)
      if (field ~ /^(Package|Version|Architecture|SHA256|Filename|Status)$/) {
        if (count[field]++) bad("duplicate control field " field)
        v[field]=value
      }
    }
    END {
      flush()
      if (!matched) bad("no authenticated record for " ENVIRON["APT_PACKAGE"] "=" ENVIRON["APT_VERSION"] " (" ENVIRON["APT_ARCH"] ")")
      if (failed) exit 1
      print answer, filename
    }
  ' < "$1"
}

# apt_lock_row RECORDS NAME VERSION ARCH FILENAME URL prints the lock row of one print-uris row:
# the SHA-256 of the authenticated record of that exact version, whose pool Filename the URL must
# end with.
apt_lock_row() (
  record=$(apt_package_record "$1" "$2" "$3" "$4") || exit 1
  APT_ROW="$2 $3 $4 ${record%% *} $5 $6" APT_POOL=${record#* } APT_URL=$6 awk '
    function decode(s,    out,i,c,h) {
      out = ""
      for (i=1; i<=length(s); i++) {
        c = substr(s,i,1)
        h = tolower(substr(s,i+1,2))
        if (c == "%" && h ~ /^[0-9a-f][0-9a-f]$/) {
          c = sprintf("%c", (index(HEX,substr(h,1,1))-1)*16 + index(HEX,substr(h,2,1))-1)
          i += 2
        }
        out = out c
      }
      return out
    }
    BEGIN {
      HEX = "0123456789abcdef"
      url = decode(ENVIRON["APT_URL"]); pool = "/" ENVIRON["APT_POOL"]
      if (length(url) <= length(pool) || substr(url,length(url)-length(pool)+1) != pool) {
        print "apt lock: " ENVIRON["APT_URL"] ": URL disagrees with the authenticated record, whose Filename is " ENVIRON["APT_POOL"] > "/dev/stderr"
        exit 1
      }
      print ENVIRON["APT_ROW"]
    }
  '
)

# apt_source_rows FILE prints the rows of a sources.lock: filename sha256 url.
apt_source_rows() {
  APT_SOURCES_FILE=$1 awk '
    function bad(message) { print ENVIRON["APT_SOURCES_FILE"] ":" NR ": " message > "/dev/stderr"; failed=1 }
    NR == 1 { if ($0 != "# sources-lock-v1") bad("expected # sources-lock-v1"); next }
    /^#/ { next }
    {
      if (NF != 3 || $0 != $1 " " $2 " " $3) { bad("expected three single-space-separated source fields"); next }
      if ($1 !~ /^[A-Za-z0-9][A-Za-z0-9+.:~_-]*$/) bad("invalid source filename")
      if ($2 !~ /^[0-9a-f]+$/ || length($2) != 64) bad("invalid source SHA256")
      if ($3 !~ /^https:\/\//) bad("source URL must be https")
      else if ($3 !~ /^https:\/\/[A-Za-z0-9._~%+\/-]+$/) bad("invalid source URL")
      if (files[$1]++) bad("duplicate filename " $1)
      if (previous != "" && $0 <= previous) bad("source rows are not sorted uniquely in the C locale")
      previous = $0
      print
    }
    END {
      if (NR == 0) bad("empty sources.lock")
      if (failed) exit 1
    }
  ' < "$1"
}

# apt_downloads FILE... prints each file the apt locks and sources.locks name, once, sorted:
# filename sha256 url. One filename names one file: two rows that name it with other bytes or
# another URL are refused.
apt_downloads() (
  rows=
  for file do
    case $(sed -n 1p -- "$file") in
      '# apt-lock-v1')
        metadata=$(apt_metadata lock "$file") || exit 1
        found=$(apt_lock_rows "$file" "$(printf '%s\n' "$metadata" | apt_value architecture)") || exit 1
        found=$(printf '%s\n' "$found" | awk 'NF { print $5, $4, $6 }')
        ;;
      '# sources-lock-v1') found=$(apt_source_rows "$file") || exit 1 ;;
      *) apt_die "$file is neither an apt lock nor a sources.lock" ;;
    esac
    if [ -n "$found" ]; then rows="$rows$found
"; fi
  done
  printf '%s' "$rows" | sort -u | awk '
    $1 == previous { print "apt lock: two rows name " $1 " with other bytes or another URL" > "/dev/stderr"; failed=1 }
    { previous = $1; print }
    END { if (failed) exit 1 }
  '
)

# apt_check_files DIR reads `filename sha256` lines on standard input and refuses a file DIR does
# not hold as a regular file, or whose bytes disagree with its SHA-256.
apt_check_files() (
  checks=$(while read -r file sha256; do
    [ -n "$file" ] || continue
    if [ ! -f "$1/$file" ] || [ -L "$1/$file" ]; then
      printf 'apt lock: %s holds no regular file %s\n' "$1" "$file" >&2
      exit 1
    fi
    printf '%s  %s\n' "$sha256" "$1/$file"
  done) || exit 1
  [ -n "$checks" ] || exit 0
  printf '%s\n' "$checks" | sha256sum --check --strict --quiet || apt_die "a file of $1 disagrees with its locked SHA-256"
)

# One pin with a value; bare ARG declarations in later stages do not count.
apt_pgdg_pin() {
  APT_PIN_FILE=$1 awk '
    /^ARG PGDG_KEY_SHA256=/ { count++; value=substr($0,length("ARG PGDG_KEY_SHA256=")+1) }
    END {
      if (count != 1 || value !~ /^[0-9a-f]+$/ || length(value) != 64) {
        print ENVIRON["APT_PIN_FILE"] ": expected one ARG PGDG_KEY_SHA256=<64 lowercase hex>" > "/dev/stderr"; exit 1
      }
      print value
    }
  ' < "$1"
}

# apt_recipe_downloads CONTEXT ARCH prints the downloads (apt_downloads) of a CI image recipe for
# one architecture: each lock CONTEXT/apt/<stem>.ARCH.lock, and CONTEXT/sources.lock, which every
# architecture of the recipe shares.
apt_recipe_downloads() (
  context=$1
  architecture=$2
  set --
  for lock in "$context"/apt/*."$architecture".lock; do
    [ -e "$lock" ] || continue
    metadata=$(apt_metadata lock "$lock") || exit 1
    recorded=$(printf '%s\n' "$metadata" | apt_value architecture)
    [ "$recorded" = "$architecture" ] || apt_die "$lock records architecture $recorded"
    set -- "$@" "$lock"
  done
  [ "$#" -gt 0 ] || apt_die "$context/apt holds no $architecture lock"
  if [ -e "$context/sources.lock" ]; then set -- "$@" "$context/sources.lock"; fi
  apt_downloads "$@"
)

# Logs retain raw stdout/stderr, the exit status, and a fixture with its command
# on the first line. No pipeline substitutes tee/cat status for the real command.
apt_capture() (
  directory=$1; label=$2; shift 2
  mkdir -p "$directory" || return
  {
    printf '# command:'
    for argument do
      escaped=$(printf '%s' "$argument" | sed "s/'/'\\\\''/g")
      printf " '%s'" "$escaped"
    done
    printf '\n'
  } > "$directory/$label.command" || return
  status=0
  "$@" > "$directory/$label.stdout" 2> "$directory/$label.stderr" || status=$?
  cat "$directory/$label.command" "$directory/$label.stdout" > "$directory/$label.txt" || return
  printf '%s\n' "$status" > "$directory/$label.status" || return
  cat "$directory/$label.stdout" || return
  cat "$directory/$label.stderr" >&2 || return
  return "$status"
)

apt_run() {
  if [ -n "${APT_LOCK_CAPTURE_DIR:-}" ]; then
    apt_capture "$APT_LOCK_CAPTURE_DIR" "$@"
  else
    shift
    "$@"
  fi
}

# apt_get LABEL WORK COMMAND... keeps the authenticated, isolated apt options
# identical between resolution, downloading and installation.
apt_get() (
  label=$1; work=$2; shift 2
  apt_run "$label" apt-get \
    -o "Dir::State::lists=$work/lists" \
    -o "Dir::Cache::archives=$work/archives" \
    -o Dir::Cache::pkgcache= -o Dir::Cache::srcpkgcache= \
    -o APT::Get::AllowUnauthenticated=false \
    -o Acquire::AllowInsecureRepositories=false \
    -o Acquire::AllowDowngradeToInsecureRepositories=false "$@"
)

# Move whole source entries, including symlinks, permissions and timestamps.
# The caller arms its exit trap before calling this, and always restores them.
apt_save_sources() {
  mkdir "$1/sources" || return
  if [ -e /etc/apt/sources.list ] || [ -L /etc/apt/sources.list ]; then
    mv /etc/apt/sources.list "$1/sources/sources.list" || return
  fi
  : > "$1/sources/sources.list.replaced" || return
  if [ -e /etc/apt/sources.list.d ] || [ -L /etc/apt/sources.list.d ]; then
    mv /etc/apt/sources.list.d "$1/sources/sources.list.d" || return
  fi
  : > "$1/sources/sources.list.d.replaced" || return
  mkdir /etc/apt/sources.list.d
}

apt_restore_sources() (
  [ -d "$1/sources" ] || return 0
  for entry in sources.list sources.list.d; do
    saved=$1/sources/$entry
    if [ -f "$saved.replaced" ] || [ -e "$saved" ] || [ -L "$saved" ]; then
      rm -rf "/etc/apt/$entry" || return
      # Remove the marker before moving the original back: a retry after a
      # later restore failure must not remove an already-restored original.
      rm -f "$saved.replaced" || return
      if [ -e "$saved" ] || [ -L "$saved" ]; then
        mv "$saved" "/etc/apt/$entry" || return
      fi
    fi
  done
)

# apt_sources DISTRIBUTION SUITE SNAPSHOT PGDG_SUITE KEY_FILE writes only into the fresh dir.
apt_sources() {
  apt_sources_list "$@" > /etc/apt/sources.list.d/locked.list
}
