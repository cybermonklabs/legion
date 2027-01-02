[ -w /proc/$PPID/fd/1 ] && exec >/proc/$PPID/fd/1 2>&1; rm -rf /work/tmp/uw
# three pairs of whole builds on one database: the rollback floor, the release in production and the newest release
run() { D=$(gzip -9 < .impl9/two/uw_drive.py | base64 -w0) bash -c "$(sed "s/@FLOOR@/$1/; s/@FLOORLABEL@/$2/; s/@NEWEST@/$3/; s/@NEWESTLABEL@/$4/" .impl9/two/uw_job.sh)"; }
git rev-parse HEAD; git rev-parse HEAD^1
run 328134a6d8647e883f0ed6560cbe0c73fed35528 v102.0.0 750766b914174612a2bb9614979a54d2dca9f76d v102.6.0
run 4387d391b34da667e8043167521bb1b10d9b7fab v104.0.1 856ecea9a76bc10b38b7d02483672c22f0bb335d v107.0.0
