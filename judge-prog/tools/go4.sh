cd /legion/scratch/tmp/impl/judge-prog
STAT=25 bash tools/shipto.sh judge-prog-c4 64ecbe0df5125f5350a0eab1af65641446a1fd07 c4 c4.txt legion/INFRA-9351.login-judge-program
c=$(git -C ../w-lossj rev-parse refs/keep/judge-prog-c4); E=//packages/envoy
TITLE="envoy-login in the image and the guide" bash tools/run.sh c4 $c $E:go_vet_linux $E:go_vet_darwin //:gazelle_test $E/internal/envoylogin:envoylogin_test $E/internal/smoke:smoke_test $E/internal/dispatch/architecture/notes:notes_front_matter_test $E/internal/cipher/natscallout:natscallout_test $ARCH
