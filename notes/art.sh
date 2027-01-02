# usage: art.sh <pattern> <log>...; the times of the tests that the stored archives of these runs hold
D=/legion/scratch/tmp/fd; p=$1; shift
for l in "$@"; do u=$(grep -aoE 'gs://[^ ]*artifacts.tar.gz' $D/$l.log | head -1); mkdir -p $D/art/$l; [ -s $D/art/$l/a.tgz ] || gcloud storage cp -q "$u" $D/art/$l/a.tgz >/dev/null 2>&1; echo "== $l $(stat -c %s $D/art/$l/a.tgz)"; python3 -I $D/times.py $D/art/$l/a.tgz "$p" | sort -u | head -${MAXL:-14}; done
