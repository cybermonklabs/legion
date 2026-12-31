# image.sh <root dir>: the postgres image of this Job's own server, unpacked and checked by its digests, and img(), which runs one of its programs by its own loader. INFRA-7171's architect proved the way in run 20261231T174217Z-5fb253c62e86-1e21
image() { local D=9521c4ab0b2ae31cd2bcd7463955935f0d0ed836af89895f74ecc708a3314442 M=http://metadata.google.internal/computeMetadata/v1/instance region B d l i=0 t0=$SECONDS x p b; W=$1 R=$1/root; mkdir -p $W/l $R $W/loc
  region=$(curl -fsS --max-time 5 -H 'Metadata-Flavor: Google' $M/zone); region=${region##*/}; region=${region%-*}
  tok() { curl -fsS --max-time 10 --retry 3 -H 'Metadata-Flavor: Google' $M/service-accounts/default/token | jq -er .access_token; }
  B=${IMAGE_REPO:?the image repository is not named, host and path without the region}; B=https://$region-$B
  get() { curl -q -fsSL --retry 3 --max-time 600 -H @/dev/fd/3 -H "Accept: application/vnd.oci.image.index.v1+json, application/vnd.docker.distribution.manifest.list.v2+json, application/vnd.oci.image.manifest.v1+json, application/vnd.docker.distribution.manifest.v2+json" -o "$2" -- "$1" 3<<<"Authorization: Bearer $(tok)"; }
  get $B/manifests/sha256:$D $W/m.json && echo "$D  $W/m.json" | sha256sum -c --quiet - || { echo "PROVES NOTHING: the image's manifest"; return 1; }
  if jq -e .manifests $W/m.json > /dev/null; then d=$(jq -r '[.manifests[]|select(.platform.os=="linux" and .platform.architecture=="amd64")][0].digest' $W/m.json); get $B/manifests/$d $W/m2.json && echo "${d#sha256:}  $W/m2.json" | sha256sum -c --quiet - || { echo "PROVES NOTHING: the image's second manifest"; return 1; }; else cp $W/m.json $W/m2.json; fi
  for l in $(jq -r '.layers[].digest' $W/m2.json); do i=$((i + 1)); get $B/blobs/$l $W/l/$i && echo "${l#sha256:}  $W/l/$i" | sha256sum -c --quiet - || { echo "PROVES NOTHING: layer $i of the image"; return 1; }
    tar -tf $W/l/$i 2>/dev/null | grep -E '(^|/)\.wh\.' | while read -r x; do b=$(basename "$x"); p=$R/$(dirname "$x"); if [ "$b" = .wh..wh..opq ]; then find "$p" -mindepth 1 -delete 2>/dev/null; else rm -rf "$p/${b#.wh.}"; fi; done
    tar -xf $W/l/$i -C $R --no-same-owner --exclude='.wh.*' --exclude='dev/*' 2> $W/l/$i.err || { echo "PROVES NOTHING: layer $i: $(head -2 $W/l/$i.err)"; return 1; }; rm -f $W/l/$i; done
  LD=$(ls $R/usr/lib/x86_64-linux-gnu/ld-linux-x86-64.so.2 $R/lib/x86_64-linux-gnu/ld-linux-x86-64.so.2 2>/dev/null | head -1); LP=$R/usr/lib/x86_64-linux-gnu:$R/lib/x86_64-linux-gnu:$R/usr/lib/postgresql/18/lib
  I18NPATH=$R/usr/share/i18n img /usr/bin/localedef --no-archive -i en_US -c -f UTF-8 $W/loc/en_US.utf8; [ -s $W/loc/en_US.utf8/LC_COLLATE ] || { echo 'PROVES NOTHING: no locale'; return 1; }
  echo "NAMED IMAGE: $i layers in $((SECONDS - t0)) s, $(img /usr/lib/postgresql/18/bin/postgres --version)"; }
img() { local p=$1; shift; env -u LC_ALL LOCPATH=$W/loc LANG=en_US.utf8 "$LD" --library-path "$LP" "$R$p" "$@"; }
