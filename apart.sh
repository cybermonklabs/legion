# apart.sh, to be sourced: apart ends well only on another machine than NOT_ON, the id of the machine that the command names
apart() { local id; id=$(curl -fsS --max-time 5 --retry 3 -H 'Metadata-Flavor: Google' "${METADATA:-http://metadata.google.internal}/computeMetadata/v1/instance/id"); [ -n "$id" ] || { echo "PROVES NOTHING: this machine's id cannot be read"; return 1; }
  [ "$id" != "${NOT_ON:?no machine named to stay away from}" ] || { echo 'REFUSED: this is the machine that must not be disturbed'; return 1; }; echo "NAMED MACHINE $id, another one than $NOT_ON"; }
