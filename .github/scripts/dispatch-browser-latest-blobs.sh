#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit lastpipe

if [ "$#" -ne 3 ] || [ -z "$3" ]; then
  echo "::error::dispatch-browser-latest-blobs.sh takes the download directory, the directory" \
    "to write and the id of the job that calls dispatch-browser.yaml, and was given $#" \
    "argument(s):" \
    ".github/scripts/dispatch-browser-latest-blobs.sh <download-dir> <out-dir> <job>"
  exit 1
fi
download_dir=$1
out_dir=$2
prefix=$3-blob-

list_failed() {
  echo "::error::dispatch-browser-latest-blobs.sh: could not list $1" >&2
  exit 1
}

mkdir -p "$out_dir/blob-report" "$out_dir/rows"

entries=
if [ -d "$download_dir" ]; then
  entries=$(ls -A -- "$download_dir") || list_failed "$download_dir"
fi
if [ -z "$entries" ]; then
  echo "No leg's blob artifact was downloaded into $download_dir, so $out_dir/blob-report and" \
    "$out_dir/rows are empty."
  exit 0
fi

if [ -e "$download_dir/blob-report" ] || [ -e "$download_dir/rows" ]; then
  strays=()
  if ! find "$download_dir" -mindepth 1 -maxdepth 1 -print0 | LC_ALL=C sort -z |
    while IFS= read -r -d '' path; do
      name=${path##*/}
      case "$name" in
        blob-report | rows) [ -d "$path" ] || strays+=("$name") ;;
        *) strays+=("$name") ;;
      esac
    done; then
    list_failed "$download_dir"
  fi
  if [ "${#strays[@]}" -gt 0 ]; then
    for name in "${strays[@]}"; do
      echo "::error::$download_dir/$name is not part of a leg's blob report: $download_dir" \
        "holds blob-report/ or rows/ at its top, which is how actions/download-artifact" \
        "extracts an artifact when exactly one matched, and a leg's artifact holds the" \
        "directories blob-report/ and rows/ and nothing else. This entry is in that one" \
        "artifact: upload only those two directories from the leg in" \
        ".github/workflows/dispatch-browser.yaml."
    done
    exit 1
  fi
  held=
  for part in blob-report rows; do
    [ ! -d "$download_dir/$part" ] || held="$held${held:+ and }$part/"
  done
  cp -R "$download_dir/." "$out_dir/"
  list=
  if ! (cd "$out_dir" && find blob-report rows -type f -print0) | LC_ALL=C sort -z |
    while IFS= read -r -d '' file; do
      list="$list${list:+, }$file"
    done; then
    list_failed "$out_dir"
  fi
  echo "$download_dir holds $held at its top, which is how actions/download-artifact extracts" \
    "an artifact when exactly one matched, rather than into a directory named for it. One" \
    "artifact is one leg at one attempt, so it is taken whole: ${list:-no file}."
  exit 0
fi

declare -A taken=()
declare -A taken_dir=()
declare -A passed_over=()
unreadable=()
if ! find "$download_dir" -mindepth 1 -maxdepth 1 -print0 | LC_ALL=C sort -z |
  while IFS= read -r -d '' path; do
    name=${path##*/}
    attempt=${name##*[!0-9]}
    rest=${name%"$attempt"}
    leg=
    case "$rest" in "$prefix"?*-) leg=${rest#"$prefix"}; leg=${leg%-} ;; esac
    if [ ! -d "$path" ] || [ -z "$attempt" ] || [ -z "$leg" ]; then
      unreadable+=("$name")
      continue
    fi
    number=$((10#$attempt))
    if [ -z "${taken[$leg]:-}" ]; then
      taken[$leg]=$number
      taken_dir[$leg]=$path
    elif [ "$number" -gt "${taken[$leg]}" ]; then
      passed_over[$leg]="${passed_over[$leg]:-}${passed_over[$leg]:+, }${taken[$leg]}"
      taken[$leg]=$number
      taken_dir[$leg]=$path
    else
      passed_over[$leg]="${passed_over[$leg]:-}${passed_over[$leg]:+, }$number"
    fi
  done; then
  list_failed "$download_dir"
fi

if [ "${#unreadable[@]}" -gt 0 ]; then
  for name in "${unreadable[@]}"; do
    echo "::error::$download_dir/$name is not a leg's blob report: this step reads a directory" \
      "named ${prefix}<leg>-<attempt>, where <attempt> is the run of digits at the end" \
      "(${prefix}shard-1-2, ${prefix}alone-webkit-alone-1). Name the upload in" \
      ".github/workflows/dispatch-browser.yaml that way, or narrow the download step's pattern" \
      "so it does not match this artifact."
  done
  exit 1
fi

while IFS= read -r leg; do
  [ -n "$leg" ] || continue
  src=${taken_dir[$leg]}
  for part in blob-report rows; do
    if [ -d "$src/$part" ]; then
      collision=0
      if ! find "$src/$part" -type f -print0 |
        while IFS= read -r -d '' file; do
          relative=${file#"$src/$part/"}
          if [ -e "$out_dir/$part/$relative" ]; then
            echo "::error::multiple selected legs supplied $part/$relative; refusing to overwrite it" >&2
            collision=1
          fi
        done; then
        list_failed "$src/$part"
      fi
      [ "$collision" -eq 0 ] || exit 1
      cp -R "$src/$part/." "$out_dir/$part/"
    fi
  done
  if [ -n "${passed_over[$leg]:-}" ]; then
    echo "$leg: attempt ${taken[$leg]}, passing over attempt(s) ${passed_over[$leg]}"
  else
    echo "$leg: attempt ${taken[$leg]}"
  fi
done <<< "$(printf '%s\n' "${!taken[@]}" | LC_ALL=C sort)"

echo "Selected ${#taken[@]} leg(s) into $out_dir."
