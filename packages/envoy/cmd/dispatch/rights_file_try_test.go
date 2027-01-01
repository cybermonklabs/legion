package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	fileJanuary = `0001
0002
0003
0004
0005
0006
0007
0008
0009
0010
0011
0012
0013
0014
0015
0016
0017
0018
0019
0020
0021
0022
0023
0024
0025
0026
0027
0028
0029
0030
0031
0032
0033
0034
0035
0036
0037
0038
0039
0040
0041
0042
0043
0044
0045
0046
0047
0048
0049
0050
0051
0052
0053
0054
0055
0056
0057
0058
0059
0060
0061
0062
0063
0064
0065
0066
0067
0068
0069
0070
0071
0072
0073
0074
0075
0076
0077
0078
0079
0080
0081
0082
0083
0084
0085
0086
0087
0088
0089
0090
0091
0092
0093
0094
0095
0096
0097
0098
0099
0100
0101
0102
0103
0104
0105
0106
0107
0108
0109
0110
0111
0112
0113
0114
0115
0116
0117
0118
0119
0120
0121
0122
0123
0124
0125
0126
0127
0128
0129
0130
0131
0132
0133
0134
0135
0136
0137
0138
0139
0140
0141
0142
0143
0144
0145
0146
0147
0148
0149
0150
0151
0152
0153
0154
0155
0156
0157
0158
0159
0160
0161
20261028195714
20261101030537
20261101030538
20261101143201
20261101143203
20261101143211
20261101143212
20261101144855
20261101144901
20261101162254
20261101180039
20261101181500
20261101181501
20261101181502
20261101182419
20261101182426
20261101182433
20261101182440
20261101182447
20261101182454
20261101182501
20261101182508
20261101182515
20261101182522
20261101183525
20261102001033
20261102110000
20261102110100
20261102110200
20261102122200
20261102122300
20261102122400
20261102233625
20261102233626
20261102233627
20261102233628
20261102233629
20261102233630
20261103070013
20261103085452
20261103170923
20261103205037
20261103205038
20261103205039
20261103205040
20261103205041
20261103205042
20261104010400
20261104093000
20261105014808
20261105070440
20261105075455
20261105083800
20261105084017
20261105093500
20261105093501
20261105093502
20261105093503
20261105093505
20261105093507
20261105112616
20261105121325
20261105145242
20261105145243
20261105152945
20261105204141
20261105232931
20261106020619
20261106215223
20261107194001
20261107203841
20261107234701
20261108015800
20261108070000
20261108070100
20261109013400
20261109022248
20261109051232
20261109120000
20261109120100
20261109215947
20261109221325
20261110004829
20261110030133
20261110064913
20261110132532
20261110155257
20261110214252
20261110224508
20261111002444
20261111002445
20261111015507
20261111043000
20261111043100
20261111043200
20261111060005
20261111210103
20261111212235
20261112004945
20261112024320
20261113230000
20261114020013
20261114081434
20261114081435
20261114081436
20261114100038
20261115051200
20261115091510
20261115100924
20261115130000
20261115182525
20261115200014
20261116015042
20261116015056
20261116015736
20261116035709
20261116081010
20261116081157
20261116085957
20261116094741
20261116112354
20261116163813
20261116172615
20261116221539
20261116232217
20261116235202
20261117002006
20261117002045
20261117022936
20261117025900
20261117025901
20261117025902
20261117025903
20261117025904
20261117025905
20261117025906
20261117025907
20261117025908
20261117025909
20261117025910
20261117042519
20261117093000
20261117093337
20261117100000
20261117100001
20261117100002
20261117100003
20261117100007
20261117100008
20261117100010
20261117100015
20261117100016
20261117100019
20261117100023
20261117190118
20261118011208
20261118011258
20261118011345
20261118020802
20261118115645
20261118161237
20261118181230
20261118212431
20261119000230
20261119020700
20261119020800
20261119020900
20261119021000
20261119050001
20261119050002
20261119050003
20261119050006
20261120004315
20261120004316
20261120004317
20261120020130
20261120021308
20261120023712
20261120122600
20261120122700
20261120131444
20261120140001
20261120140002
20261120140003
20261120140004
20261120140005
20261120140006
20261120140007
20261120140008
20261120150130
20261120204136
20261120222732
20261120222733
20261121043859
20261121060636
20261121130000
20261121150000
20261121150500
20261121151307
20261121160853
20261121165416
20261121173500
20261121192718
20261121200500
20261122230406
20261122230407
20261123080000
20261123174710
20261123174720
20261124011834
20261124011835
20261124011836
20261124011837
20261124011838
20261124034909
20261124122030
20261124134448
20261124162630
20261124162631
20261125002856
20261125005337
20261125120100
20261125120101
20261125120102
20261125120103
20261125125701
20261125125702
20261125125703
20261125131000
20261125131100
20261125133328
20261125143901
20261125144002
20261125163550
20261125163551
20261125163552
20261125163553
20261125163554
20261126005333
20261126040000
20261126040100
20261126040200
20261126040300
20261126040400
20261126040500
20261126040600
20261126050002
20261126050007
20261126203311
20261127073000
20261127112234
20261127114415
20261127133240
20261128041128
20261128062654
20261128154633
20261128161114
20261128175523
20261128191029
20261128205540
20261128234500
20261129030553
20261129073059
20261129073229
20261129073547
20261129073743
20261129143843
20261129151022
20261129191113
20261129192543
20261129203708
20261130021129
20261130044848
20261130115613
20261130120654
20261130120828
20261130131122
20261130131123
20261130131124
20261130131125
20261130131126
20261130131127
20261130131128
20261130131129
20261130131130
20261130131131
20261130131132
20261130131133
20261130131134
20261130142333
20261130181700
20261130181734
20261201015904
20261201075933
20261201081635
20261201082431
20261201082432
20261201131239
20261201141645
20261201193844
20261202010918
20261202010919
20261202010920
20261202061244
20261202072449
20261202165325
20261202192055
20261202231036
20261202233927
20261203071000
20261203071001
20261203072649
20261203074731
20261203074732
20261203075924
20261203080541
20261203094524
20261203094525
20261203101732
20261203101733
20261203101734
20261203111020
20261203134531
20261203165018
20261203165019
20261203165020
20261203165021
20261203165022
20261203165023
20261203165024
20261203165025
20261203165026
20261203165027
20261203183106
20261203200310
20261203222217
20261203222218
20261204071104
20261204071105
20261204090404
20261204094500
20261204123440
20261204123441
20261204124950
20261204124951
20261204124952
20261204124953
20261204124954
20261204150510
20261204160000
20261205093459
20261205103100
20261205103101
20261205103102
20261205112557
20261205120502
20261205141619
20261205233000
20261205233001
20261206010000
20261206010001
20261206010100
20261206010101
20261206010102
20261206010103
20261206012053
20261206023335
20261206023336
20261206023337
20261206044103
20261206082611
20261206090012
20261206090013
20261206090014
20261206090015
20261206090016
20261206090017
20261206090018
20261206090019
20261206090020
20261206090021
20261206090022
20261206090023
20261206090024
20261206090025
20261206092814
20261206095642
20261206095643
20261206095644
20261206095645
20261206113015
20261206125702
20261206131500
20261206134926
20261206140000
20261206140100
20261206162945
20261206233626
20261207014407
20261207023303
20261207062052
20261207080200
20261207080201
20261207134734
20261207200400
20261207200415
20261207200433
20261207204505
20261208014858
20261208053027
20261208055908
20261208135834
20261208152428
20261208205451
20261208222018
20261208235619
20261209061329
20261209083726
20261209140658
20261209152803
20261210003351
20261210003352
20261210035042
20261210055750
20261210061216
20261210080924
20261210180602
20261210181500
20261210230405
20261210232943
20261211013535
20261211023000
20261211023100
20261211035406
20261211052323
20261211052420
20261211052443
20261211100639
20261211125128
20261211210457
20261211221433
20261212000635
20261212052520
20261212052521
20261212052522
20261212052523
20261212052524
20261212052525
20261212052526
20261212064519
20261212070412
20261212070437
20261212070505
20261212070521
20261212070554
20261212092902
20261212195151
20261212234329
20261212234330
20261212234331
20261212234332
20261212234333
20261212234334
20261212234335
20261212234336
20261212234337
20261212234338
20261212234339
20261212234340
20261212234341
20261212234342
20261212234343
20261212234344
20261212234345
20261212234346
20261212234347
20261212234348
20261212234349
20261212234350
20261212234351
20261212234352
20261213070000
20261213074229
20261213152844
20261213171915
20261213172823
20261213174558
20261213175309
20261213180643
20261213191810
20261214010117
20261214022613
20261215043907
20261215074101
20261215080457
20261215080458
20261215080459
20261215080500
20261215080501
20261215124727
20261215213326
20261216090829
20261216092429
20261216202029
20261216210824
20261217000531
20261217024204
20261217042125
20261217054951
20261217064910
20261217070053
20261217070054
20261217083607
20261217084804
20261217112819
20261217112820
20261217112821
20261217165231
20261217165232
20261217175329
20261217230838
20261217234431
20261218043224
20261218084040
20261218084107
20261218084108
20261218151056
20261218160046
20261218171509
20261218171510
20261218171511
20261218171512
20261218171513
20261218171514
20261218171515
20261218171516
20261218172425
20261218172426
20261218172619
20261218183802
20261218234549
20261219040000
20261219115016
20261219225547
20261220000107
20261220005643
20261220063613
20261220103500
20261220122548
20261220151619
20261220171500
20261221001222
20261221010251
20261221015400
20261221015401
20261221015402
20261221015403
20261221015404
20261221015405
20261221015406
20261221015407
20261221015408
20261221015409
20261221015410
20261221015411
20261221015412
20261221025214
20261221052955
20261221052956
20261221052957
20261221052958
20261221052959
20261221055911
20261221080933
20261221081300
20261221081301
20261221081302
20261221082654
20261221084215
20261221100612
20261221120305
20261221144802
20261221201232
20261221211037
20261221220000
20261221220100
20261221224053
20261221224054
20261221234500
20261222010748
20261222010749
20261222010750
20261222023259
20261222032900
20261222051742
20261222054128
20261222072730
20261222114300
20261222114350
20261222135642
20261222135742
20261222135800
20261222135801
20261222141718
20261222141800
20261222141900
20261222142000
20261222142001
20261222142100
20261222142144
20261222162113
20261222174908
20261222175000
20261222175100
20261222175200
20261222175300
20261222175301
20261222175302
20261222175303
20261222175304
20261222175305
20261222175306
20261222175307
20261222175308
20261222175309
20261222175310
20261222175400
20261222194300
20261222194310
20261222194400
20261222194500
20261222194900
20261222194901
20261222194902
20261222210429
20261222210717
20261222211500
20261222213930
20261222230001
20261222230002
20261222230003
20261222230004
20261222230005
20261222230006
20261222230007
20261222230008
20261222230009
20261222235000
20261223003600
20261223010727
20261223015205
20261223032145
20261223032336
20261223032820
20261223035128
20261223055133
20261223055212
20261223055221
20261223055229
20261223055238
20261223055249
20261223055257
20261223055711
20261223064545
20261223064553
20261223070000
20261223070001
20261223070002
20261223070100
20261223070200
20261223070300
20261223075556
20261223085841
20261223090100
20261223090101
20261223090102
20261223090103
20261223090104
20261223090105
20261223120055
20261223121654
20261223141033
20261223141153
20261223153001
20261223153711
20261223182915
20261223213700
20261223215101
20261223222742
20261223223505
20261223224056
20261223224426
20261223225043
20261223225044
20261223225045
20261223225046
20261223225152
20261224000932
20261224001500
20261224021908
20261224022140
20261224024523
20261224024627
20261224025203
20261224030000
20261224030048
20261224030139
20261224030234
20261224030322
20261224030402
20261224030415
20261224030516
20261224030555
20261224030616
20261224030628
20261224030640
20261224030651
20261224031500
20261224032541
20261224033128
20261224033129
20261224033130
20261224033131
20261224034322
20261224040000
20261224044158
20261224044221
20261224044251
20261224044338
20261224044413
20261224044414
20261224052013
20261224062257
20261224090108
20261224115352
20261224142603
20261224144057
20261224163837
20261224180034
20261224201702
20261224203453
20261224210000
20261224210442
20261224235001
20261225014835
20261225014847
20261225015405
20261225025140
20261225025459
20261225031719
20261225031906
20261225050204
20261225050738
20261225052826
20261225053438
20261225061410
20261225062113
20261225072844
20261225081157
20261225081739
20261225082107
20261225082439
20261225092611
20261225092945
20261225110123
20261225111033
20261225113000
20261225114151
20261225121819
20261225132501
20261225133430
20261225134546
20261225135946
20261225163000
20261225163001
20261225163002
20261225163003
20261225163004
20261225163005
20261225163012
20261225163013
20261225163014
20261225163015
20261225163730
20261225181936
20261225194950
20261225194951
20261225194952
20261225194953
20261225212227
20261225214125
20261225215433
20261225215852
20261225233023
20261225235004
20261226015608
20261226024044
20261226035225
20261226042116
20261226044647
20261226082000
20261226121850
20261226161300
20261226164836
20261226185606
20261226190330
20261226191606
20261226200346
20261226202106
20261226221914
20261226231808
20261226232135
20261226233208
20261227025657
20261227072855
20261227091410
20261227093829
20261227101737
20261227102834
20261227104800
20261227145205
20261227145517
20261227145824
20261227192552
20261227193000
20261227193807
20261227194016
20261227200614
20261227223138
20261228000032
20261228015223
20261228022900
20261228052543
20261228073611
20261228080402
20261228083452
20261228084004
20261228100954
20261228103847
20261228105606
20261228110421
20261228115710
20261228115716
20261228115931
20261228132758
20261228132832
20261228143228
20261228145000
20261228145500
20261228145600
20261228150000
20261228150206
20261228150207
20261228150500
20261228150503
20261228154500
20261228155558
20261228170321
20261228183200
20261228185300
20261228190652
20261228192300
20261228205500
20261228210345
20261228210354
20261228222140
20261228224100
20261228233500
20261229000827
20261229010500
20261229015639
20261229043957
20261229051000
20261229051001
20261229054329
20261229060000
20261229060001
20261229060320
20261229060400
20261229063000
20261229063001
20261229063002
20261229063003
20261229063508
20261229064000
20261229070052
20261229070214
20261229070231
20261229073128
20261229080001
20261229080002
20261229080003
20261229080004
20261229080005
20261229080006
20261229080007
20261229080008
20261229080009
20261229080010
20261229080011
20261229080012
20261229080013
20261229080014
20261229080015
20261229080016
20261229080017
20261229080018
20261229080019
20261229080020
20261229080021
20261229080022
20261229080023
20261229080024
20261229080025
20261229080026
20261229080027
20261229080028
20261229080029
20261229080030
20261229080031
20261229080032
20261229080033
20261229080034
20261229080035
20261229080036
20261229080037
20261229080038
20261229080039
20261229080040
20261229080041
20261229080042
20261229080043
20261229080044
20261229080045
20261229080046
20261229080047
20261229080048
20261229080049
20261229080050
20261229080051
20261229080052
20261229080053
20261229080054
20261229080055
20261229080056
20261229080057
20261229080058
20261229080059
20261229080100
20261229080101
20261229080102
20261229080103
20261229080104
20261229080105
20261229080106
20261229080107
20261229080108
20261229080109
20261229080110
20261229080111
20261229080112
20261229080113
20261229080114
20261229080115
20261229080116
20261229080117
20261229080118
20261229080119
20261229080120
20261229080121
20261229080122
20261229080123
20261229080124
20261229080125
20261229080126
20261229080127
20261229080128
20261229080129
20261229080130
20261229080131
20261229080201
20261229080202
20261229080203
20261229080204
20261229080205
20261229080206
20261229080207
20261229080208
20261229080209
20261229080210
20261229080211
20261229080212
20261229080213
20261229080214
20261229080215
20261229080216
20261229080217
20261229080218
20261229080219
20261229080220
20261229080221
20261229080222
20261229080223
20261229080224
20261229080225
20261229080226
20261229080227
20261229080228
20261229080229
20261229080230
20261229080231
20261229080232
20261229080233
20261229080234
20261229080235
20261229080236
20261229080237
20261229080238
20261229080239
20261229080241
20261229080300
20261229080301
20261229080302
20261229080303
20261229080304
20261229080305
20261229080306
20261229080707
20261229080708
20261229080759
20261229092756
20261229100937
20261229101013
20261229114100
20261229120045
20261229151922
20261229185600
20261229230807
20261230000616
20261230003420
20261230064514
20261230065219
20261230065220
20261230073259
20261230073300
20261230080000
20261230090303
20261230094000
20261230101500
20261230121403
20261230125920
20261230134816
20261230165500
20261230170000
20261230170001
20261230170002
20261230170058
20261230170100
20261230183000
20261231114028
20261231124500
20261231191500
20261231202300
20261231234500`
	fileRights  = `-- rights.sql, version 2: the access rights on functions that a restore without them lost, from the 41 migration files with such statements that January's copy (server 93d02b75b0ad) counts as applied, in their order.
-- psql -X -U dispatch -d dispatch -f rights.sql   (without ON_ERROR_STOP: a function that is gone gives 42883 and is passed over)
-- It does not give back rights on tables or the default rights of later tables.
-- from 20261218171509_priority_members_owner_rights.up.sql
revoke execute on function public.priority_members_recompute(text[], text, boolean) from public;
revoke execute on function public.priority_members_lock() from public;
revoke execute on function public.priority_members_lock_shared() from public;
revoke execute on function public.priority_members_trigger_lock(text, boolean) from public;
revoke execute on function public.priority_members_mark_exclusive() from public;
revoke execute on function public.issues_priority_members_recompute() from public;
revoke execute on function public.priority_tuples_priority_members_recompute() from public;
revoke execute on function public.issues_priority_members_delete() from public;
revoke execute on function public.issues_priority_members_fields() from public;
revoke execute on function public.issues_priority_members_pair() from public;
revoke execute on function public.issues_priority_members_rank() from public;
-- from 20261218171510_priority_members_event_hour.up.sql
revoke execute on function public.priority_members_event_hour() from public;
-- from 20261222230001_meaning_vectors_readable_copies.up.sql
revoke all on function public.meaning_vectors_owner_hidden() from public;
revoke all on function public.meaning_vectors_document_marked() from public;
revoke all on function public.meaning_vectors_document_unmarked() from public;
-- from 20261223070001_meaning_vectors_repeat_queue.up.sql
revoke all on function public.meaning_vectors_queue_repeats() from public;
-- from 20261223070002_meaning_vectors_repeat_text_change.up.sql
revoke all on function public.meaning_vectors_queue_text_change() from public;
-- from 20261225163001_viewer_functions.up.sql
revoke execute on function public.dispatch_privacy_active() from public;
grant execute on function public.dispatch_privacy_active() to dispatch_app;
revoke execute on function public.dispatch_viewer_projects() from public;
grant execute on function public.dispatch_viewer_projects() to dispatch_app;
-- from 20261225163004_request_projection_owners.up.sql
revoke execute on function public.priority_members_recompute(text[], text, boolean) from public;
grant execute on function public.priority_members_recompute(text[], text, boolean) to dispatch_app;
revoke execute on function public.issue_resolved_recompute(text[], boolean) from public;
grant execute on function public.issue_resolved_recompute(text[], boolean) to dispatch_app;
-- from 20261225163005_role_for_build_function.up.sql
revoke all on function public.dispatch_role_for_build(integer) from public;
grant execute on function public.dispatch_role_for_build(integer) to dispatch_app;
-- from 20261225194952_issue_inheritance_function.up.sql
revoke execute on function public.dispatch_issue_inheritance(text[], timestamptz) from public;
revoke execute on function public.dispatch_issue_inheritance(text[], timestamptz) from dispatch_app;
revoke execute on function public.dispatch_issue_inherited_values(text[], timestamptz) from public;
grant execute on function public.dispatch_issue_inherited_values(text[], timestamptz) to dispatch_app;
-- from 20261225194953_issue_search_function.up.sql
revoke execute on function public.dispatch_issue_search_keys(tsquery, text, bigint) from public;
grant execute on function public.dispatch_issue_search_keys(tsquery, text, bigint) to dispatch_app;
-- from 20261227193000_priority_members_lock_shared_grant.up.sql
grant execute on function public.priority_members_lock_shared() to dispatch_app;
-- from 20261228185300_rank_revision_readers.up.sql
revoke execute on function public.dispatch_read_issue_rank_revision(text) from public;
grant execute on function public.dispatch_read_issue_rank_revision(text) to dispatch_app;
revoke execute on function public.dispatch_read_project_rank_revision(text) from public;
grant execute on function public.dispatch_read_project_rank_revision(text) to dispatch_app;
revoke execute on function public.dispatch_read_issue_rank_revisions(text[]) from public;
grant execute on function public.dispatch_read_issue_rank_revisions(text[]) to dispatch_app;
-- from 20261228190652_qualified_need_activation.up.sql
revoke execute on function public.begin_qualified_need_activation(uuid) from public;
revoke execute on function public.finish_qualified_need_activation(uuid, uuid[]) from public;
revoke execute on function public.cancel_qualified_need_activation(uuid) from public;
-- from 20261229060000_trigger_functions_closed.up.sql
revoke execute on function public.artifact_deletions_question_revisions() from public;
revoke execute on function public.artifact_review_content_sha256_insert() from public;
revoke execute on function public.artifact_review_content_sha256_update() from public;
revoke execute on function public.artifact_reviews_carries_version() from public;
revoke execute on function public.artifact_reviews_event_seq() from public;
revoke execute on function public.artifact_versions_authors_shape() from public;
revoke execute on function public.artifact_versions_document_search() from public;
revoke execute on function public.artifact_versions_file_text() from public;
revoke execute on function public.artifact_versions_issues_search() from public;
revoke execute on function public.artifact_versions_question_revisions() from public;
revoke execute on function public.artifact_versions_search() from public;
revoke execute on function public.artifact_versions_search_items_queue() from public;
revoke execute on function public.artifact_versions_version_count() from public;
revoke execute on function public.artifacts_question_revisions() from public;
revoke execute on function public.artifacts_ref_key() from public;
revoke execute on function public.artifacts_scope_marks() from public;
revoke execute on function public.asks_default_approval_requested_version() from public;
revoke execute on function public.asks_normalize_approval_documents() from public;
revoke execute on function public.asks_normalize_approved_carries_version() from public;
revoke execute on function public.asks_question_revisions() from public;
revoke execute on function public.asks_scope_marks() from public;
revoke execute on function public.asks_search() from public;
revoke execute on function public.asks_search_term_queue() from public;
revoke execute on function public.asks_written_version() from public;
revoke execute on function public.backlink_count_epochs_rise() from public;
revoke execute on function public.backlink_counts_guard() from public;
revoke execute on function public.backlink_mark_artifacts() from public;
revoke execute on function public.backlink_mark_ask_block_refs() from public;
revoke execute on function public.backlink_mark_ask_blocks() from public;
revoke execute on function public.backlink_mark_block_refs() from public;
revoke execute on function public.backlink_mark_comment_block_refs() from public;
revoke execute on function public.backlink_mark_comment_blocks() from public;
revoke execute on function public.backlink_mark_document_blocks() from public;
revoke execute on function public.backlink_mark_graph_nodes() from public;
revoke execute on function public.backlink_mark_graph_tuples() from public;
revoke execute on function public.backlink_mark_message_block_refs() from public;
revoke execute on function public.backlink_mark_message_blocks() from public;
revoke execute on function public.backlink_mark_refs() from public;
revoke execute on function public.backlink_mark_truncate() from public;
revoke execute on function public.block_grammar_owe() from public;
revoke execute on function public.block_schema_changed() from public;
revoke execute on function public.broker_revocations_notify() from public;
revoke execute on function public.check_scope_owe_applicability() from public;
revoke execute on function public.check_scope_owe_document_version() from public;
revoke execute on function public.check_scope_owe_former_head() from public;
revoke execute on function public.check_scope_owe_head() from public;
revoke execute on function public.check_scope_owe_link() from public;
revoke execute on function public.check_scope_owe_window_repository() from public;
revoke execute on function public.check_states_notify_unstamped_publication() from public;
revoke execute on function public.check_states_owe_check_block() from public;
revoke execute on function public.check_states_owe_ci_role_holders() from public;
revoke execute on function public.check_states_owe_external_link() from public;
revoke execute on function public.check_states_owe_former_head() from public;
revoke execute on function public.check_states_owe_head() from public;
revoke execute on function public.check_states_owe_issue_tree() from public;
revoke execute on function public.check_states_owe_merge_basis() from public;
revoke execute on function public.check_states_owe_project() from public;
revoke execute on function public.check_states_owe_project_approval_requirement() from public;
revoke execute on function public.check_states_owe_reparented_approval() from public;
revoke execute on function public.check_states_owe_result() from public;
revoke execute on function public.check_states_owe_retraction() from public;
revoke execute on function public.check_states_owe_verification_approval() from public;
revoke execute on function public.check_states_owed_notify_later() from public;
revoke execute on function public.ci_check_map_heads_owe() from public;
revoke execute on function public.comment_list_marks_guard() from public;
revoke execute on function public.comment_side_table_watermark() from public;
revoke execute on function public.comment_watermarks_guard() from public;
revoke execute on function public.comments_question_revisions() from public;
revoke execute on function public.comments_scope_marks() from public;
revoke execute on function public.comments_search() from public;
revoke execute on function public.comments_search_term_queue() from public;
revoke execute on function public.comments_watermark() from public;
revoke execute on function public.comments_written_version() from public;
revoke execute on function public.dashboard_builds_last_live() from public;
revoke execute on function public.delivery_forget_title_only_keys() from public;
revoke execute on function public.delivery_intents_notify() from public;
revoke execute on function public.delivery_pull_requests_changed() from public;
revoke execute on function public.delivery_rank_commit_inputs() from public;
revoke execute on function public.delivery_rank_issue_revision() from public;
revoke execute on function public.delivery_rank_link_revision() from public;
revoke execute on function public.delivery_rank_queue_inputs() from public;
revoke execute on function public.delivery_rank_setting_revision() from public;
revoke execute on function public.delivery_rank_visibility_revision() from public;
revoke execute on function public.delivery_run_jobs_changed() from public;
revoke execute on function public.delivery_runs_changed() from public;
revoke execute on function public.delivery_session_groups_changed() from public;
revoke execute on function public.delivery_settings_changed() from public;
revoke execute on function public.document_block_versions_owe() from public;
revoke execute on function public.document_blocks_owe_asks_added() from public;
revoke execute on function public.document_blocks_owe_asks_gone() from public;
revoke execute on function public.document_blocks_owe_asks_moved() from public;
revoke execute on function public.document_blocks_question_revisions() from public;
revoke execute on function public.document_edit_notices_notify() from public;
revoke execute on function public.document_search_items_queue() from public;
revoke execute on function public.document_search_term_queue() from public;
revoke execute on function public.embeddings_enqueue_issue() from public;
revoke execute on function public.embeddings_enqueue_issue_spec() from public;
revoke execute on function public.embeddings_label_project_key() from public;
revoke execute on function public.embeddings_write_counts_append() from public;
revoke execute on function public.event_recipients_deleted() from public;
revoke execute on function public.event_recipients_truncated() from public;
revoke execute on function public.events_issue_last_event_delete() from public;
revoke execute on function public.events_issue_last_event_insert() from public;
revoke execute on function public.events_issue_last_event_truncate() from public;
revoke execute on function public.events_issue_sessions_deleted() from public;
revoke execute on function public.events_issue_sessions_inserted() from public;
revoke execute on function public.events_issue_sessions_truncated() from public;
revoke execute on function public.events_issue_sessions_updated() from public;
revoke execute on function public.events_notify() from public;
revoke execute on function public.events_session_title() from public;
revoke execute on function public.forget_pull_request_base_observation() from public;
revoke execute on function public.github_rate_limits_write() from public;
revoke execute on function public.github_read_attempts_notify() from public;
revoke execute on function public.graph_nodes_question_revisions() from public;
revoke execute on function public.graph_nodes_scope_marks() from public;
revoke execute on function public.graph_tuples_question_revisions() from public;
revoke execute on function public.issue_components_issue_resolved() from public;
revoke execute on function public.issue_facts_changed() from public;
revoke execute on function public.issue_filings_changed() from public;
revoke execute on function public.issue_folds_truncate() from public;
revoke execute on function public.issue_folds_write() from public;
revoke execute on function public.issues_issue_list_times() from public;
revoke execute on function public.issues_issue_resolved() from public;
revoke execute on function public.issues_key_has_project_prefix() from public;
revoke execute on function public.issues_never_appended_truncate() from public;
revoke execute on function public.issues_never_appended_write() from public;
revoke execute on function public.issues_open_notify() from public;
revoke execute on function public.issues_search() from public;
revoke execute on function public.issues_search_items_queue() from public;
revoke execute on function public.issues_search_term_queue() from public;
revoke execute on function public.item_blocks_owe() from public;
revoke execute on function public.legion_observations_current() from public;
revoke execute on function public.meaning_vectors_embedding_clear_stmt() from public;
revoke execute on function public.meaning_vectors_embedding_delete_stmt() from public;
revoke execute on function public.meaning_vectors_embedding_insert() from public;
revoke execute on function public.meaning_vectors_embedding_truncate() from public;
revoke execute on function public.meaning_vectors_embedding_update() from public;
revoke execute on function public.meaning_vectors_fill_progress() from public;
revoke execute on function public.meaning_vectors_owner_changed() from public;
revoke execute on function public.merge_bot_index_staging_prefixes() from public;
revoke execute on function public.merge_bot_mark_notice_told() from public;
revoke execute on function public.merge_window_design_gate_rows() from public;
revoke execute on function public.merge_window_event_rows() from public;
revoke execute on function public.merge_window_group_rows() from public;
revoke execute on function public.merge_window_notify() from public;
revoke execute on function public.merge_window_workflow_rows() from public;
revoke execute on function public.messages_scope_marks() from public;
revoke execute on function public.messages_search() from public;
revoke execute on function public.messages_search_items_queue() from public;
revoke execute on function public.messages_search_term_queue() from public;
revoke execute on function public.owe_workflow_task_readiness_trunk() from public;
revoke execute on function public.owe_workflow_task_readiness_write() from public;
revoke execute on function public.owner_lock_legacy_arrival() from public;
revoke execute on function public.owner_lock_legacy_registration() from public;
revoke execute on function public.people_signin_epoch_advance() from public;
revoke execute on function public.project_access_question_revisions() from public;
revoke execute on function public.projects_owner_from_default() from public;
revoke execute on function public.projects_owner_kept() from public;
revoke execute on function public.projects_question_revisions() from public;
revoke execute on function public.projects_session_projects_swept() from public;
revoke execute on function public.pull_request_event_window_checks_cause() from public;
revoke execute on function public.pull_request_former_heads_close() from public;
revoke execute on function public.pull_request_heads_ci_record_expiry() from public;
revoke execute on function public.pull_request_heads_ci_version() from public;
revoke execute on function public.pull_request_heads_closed_at() from public;
revoke execute on function public.pull_request_heads_older_read() from public;
revoke execute on function public.pull_request_heads_unread_write() from public;
revoke execute on function public.pull_request_moves_owe() from public;
revoke execute on function public.pull_request_texts_keys() from public;
revoke execute on function public.pull_request_window_checks_cause() from public;
revoke execute on function public.pull_request_window_checks_version() from public;
revoke execute on function public.pull_request_window_unread_causes() from public;
revoke execute on function public.qualified_need_reader_floor() from public;
revoke execute on function public.qualified_need_track_legacy_instance() from public;
revoke execute on function public.record_launch_team_lifecycle() from public;
revoke execute on function public.record_project_made_private() from public;
revoke execute on function public.refs_decisions_forms_owe_inserted_ask_block_refs() from public;
revoke execute on function public.refs_decisions_forms_owe_inserted_block_refs() from public;
revoke execute on function public.refs_decisions_forms_owe_inserted_comment_block_refs() from public;
revoke execute on function public.refs_decisions_forms_owe_inserted_message_block_refs() from public;
revoke execute on function public.refs_decisions_forms_relay() from public;
revoke execute on function public.refs_excerpts_owed_notify() from public;
revoke execute on function public.refs_forms_owe() from public;
revoke execute on function public.refs_forms_owe_deleted() from public;
revoke execute on function public.refs_forms_owe_deleted_ask_block_refs() from public;
revoke execute on function public.refs_forms_owe_deleted_block_refs() from public;
revoke execute on function public.refs_forms_owe_deleted_comment_block_refs() from public;
revoke execute on function public.refs_forms_owe_deleted_message_block_refs() from public;
revoke execute on function public.refs_forms_owe_version() from public;
revoke execute on function public.refs_grammar_owe() from public;
revoke execute on function public.refs_grammar_owe_ask_scope() from public;
revoke execute on function public.refs_grammar_owe_version() from public;
revoke execute on function public.refs_one_source_relay() from public;
revoke execute on function public.refs_result_forms_relay() from public;
revoke execute on function public.refs_store_forms_relay() from public;
revoke execute on function public.refuse_reclaim_of_run_report_acceptance_key() from public;
revoke execute on function public.refuse_reclaim_of_run_report_key() from public;
revoke execute on function public.request_keys_wire_answer() from public;
revoke execute on function public.role_holders_mirror() from public;
revoke execute on function public.search_coverage_artifact_versions_refresh() from public;
revoke execute on function public.search_coverage_artifacts_refresh() from public;
revoke execute on function public.search_coverage_count_embeddings() from public;
revoke execute on function public.search_coverage_count_rows() from public;
revoke execute on function public.search_coverage_issue_classes() from public;
revoke execute on function public.search_coverage_issues_refresh() from public;
revoke execute on function public.search_coverage_truncated() from public;
revoke execute on function public.search_items_bm25_terms_write() from public;
revoke execute on function public.search_items_queue_by_id() from public;
revoke execute on function public.search_items_queue_notify() from public;
revoke execute on function public.search_items_queue_stamp() from public;
revoke execute on function public.search_items_word_counts_after_delete() from public;
revoke execute on function public.search_items_word_counts_after_insert() from public;
revoke execute on function public.search_items_word_counts_after_update() from public;
revoke execute on function public.server_build_announcements_notify() from public;
revoke execute on function public.server_processes_membership_notify() from public;
revoke execute on function public.sync_route_roster_session_projects() from public;
revoke execute on function public.task_progress_owe() from public;
revoke execute on function public.user_agent_thread_dismissed_clear() from public;
revoke execute on function public.user_threads_ask() from public;
revoke execute on function public.user_threads_comment() from public;
revoke execute on function public.user_threads_message() from public;
revoke execute on function public.workflow_review_checks_notify() from public;
revoke execute on function public.workflow_sync_step_link() from public;
revoke execute on function public.workflow_sync_step_node() from public;
revoke execute on function public.workflow_truncate_step_order() from public;
-- from 20261229063000_person_answers.up.sql
revoke execute on function public.person_answers_keep_events(bigint[]) from public;
revoke execute on function public.person_answers_keep_replies(uuid[]) from public;
revoke execute on function public.person_answers_ask_moved() from public;
-- from 20261229063001_events_person_answers.up.sql
revoke execute on function public.person_answers_event_written() from public;
revoke execute on function public.person_answers_event_changed() from public;
revoke execute on function public.person_answers_events_truncated() from public;
-- from 20261229063002_comments_person_answers.up.sql
revoke execute on function public.person_answers_reply_written() from public;
revoke execute on function public.person_answers_reply_changed() from public;
-- from 20261229063003_artifacts_person_answers.up.sql
revoke execute on function public.person_answers_document_moved() from public;
-- from 20261229063508_delivery_rank_trigger_owners.up.sql
revoke execute on function public.delivery_rank_issue_revision() from public;
revoke execute on function public.delivery_rank_link_revision() from public;
revoke execute on function public.delivery_rank_setting_revision() from public;
revoke execute on function public.delivery_rank_visibility_revision() from public;
revoke execute on function public.delivery_rank_queue_inputs() from public;
revoke execute on function public.delivery_rank_commit_inputs() from public;
revoke execute on function public.delivery_rank_advance_issue(text) from public;
revoke execute on function public.delivery_rank_advance_project(text) from public;
revoke execute on function public.delivery_rank_order_projects(text[]) from public;
-- from 20261229080204_session_history_complete.up.sql
revoke all on function public.dispatch_session_reader_person(text, timestamptz, boolean) from public;
-- from 20261229080205_content_writer_keys.up.sql
revoke all on function public.dispatch_recipient_keys(text, boolean) from public;
revoke all on function public.dispatch_writer_keys(jsonb, text, text, boolean, text, text, boolean, text, text, text) from public;
revoke all on function public.dispatch_writer_keys(jsonb, text, text, boolean, text, text, boolean, text, text) from public;
revoke all on function public.dispatch_writer_keys(jsonb, text, text, boolean, text, text, text) from public;
grant execute on function public.dispatch_writer_keys(jsonb, text, text, boolean, text, text, text) to dispatch_app;
revoke all on function public.dispatch_writer_keys(jsonb, text, text, boolean, text, text) from public;
grant execute on function public.dispatch_writer_keys(jsonb, text, text, boolean, text, text) to dispatch_app;
revoke all on function public.dispatch_title_writer_keys(jsonb, text, text, boolean, text, text, text) from public;
grant execute on function public.dispatch_title_writer_keys(jsonb, text, text, boolean, text, text, text) to dispatch_app;
revoke all on function public.dispatch_title_writer_keys(jsonb, text, text, boolean, text, text) from public;
grant execute on function public.dispatch_title_writer_keys(jsonb, text, text, boolean, text, text) to dispatch_app;
-- from 20261229080210_content_row_security_functions.up.sql
revoke all on function public.agent_sessions_row_security_stamp() from public;
revoke all on function public.answer_agreements_row_security_stamp() from public;
revoke all on function public.artifact_deletions_row_security_stamp() from public;
revoke all on function public.artifact_retirements_row_security_stamp() from public;
revoke all on function public.artifact_reviews_row_security_stamp() from public;
revoke all on function public.artifact_version_counts_row_security_stamp() from public;
revoke all on function public.artifact_version_forms_row_security_stamp() from public;
revoke all on function public.artifact_versions_row_security_stamp() from public;
revoke all on function public.artifacts_row_security_stamp() from public;
revoke all on function public.ask_block_state_row_security_stamp() from public;
revoke all on function public.ask_block_texts_row_security_stamp() from public;
revoke all on function public.ask_blocks_row_security_stamp() from public;
revoke all on function public.ask_followers_row_security_stamp() from public;
revoke all on function public.ask_rewrites_row_security_stamp() from public;
revoke all on function public.asks_row_security_stamp() from public;
revoke all on function public.broadcasts_row_security_stamp() from public;
revoke all on function public.check_result_retractions_row_security_stamp() from public;
revoke all on function public.check_results_row_security_stamp() from public;
revoke all on function public.check_state_serials_row_security_stamp() from public;
revoke all on function public.check_state_sets_row_security_stamp() from public;
revoke all on function public.check_states_row_security_stamp() from public;
revoke all on function public.comment_block_state_row_security_stamp() from public;
revoke all on function public.comment_block_texts_row_security_stamp() from public;
revoke all on function public.comment_blocks_row_security_stamp() from public;
revoke all on function public.comment_deliveries_row_security_stamp() from public;
revoke all on function public.comment_fallback_copies_row_security_stamp() from public;
revoke all on function public.comment_list_marks_row_security_stamp() from public;
revoke all on function public.comment_mentions_row_security_stamp() from public;
revoke all on function public.comment_thread_follows_row_security_stamp() from public;
revoke all on function public.comment_watermarks_row_security_stamp() from public;
revoke all on function public.comments_row_security_stamp() from public;
revoke all on function public.decision_keeps_row_security_stamp() from public;
revoke all on function public.definitions_row_security_stamp() from public;
revoke all on function public.delivery_intents_row_security_stamp() from public;
revoke all on function public.design_gate_changes_row_security_stamp() from public;
revoke all on function public.design_gate_publications_row_security_stamp() from public;
revoke all on function public.design_gates_row_security_stamp() from public;
revoke all on function public.doc_ask_block_authors_row_security_stamp() from public;
revoke all on function public.doc_checkpoints_row_security_stamp() from public;
revoke all on function public.doc_closed_edit_sources_row_security_stamp() from public;
revoke all on function public.doc_conditional_edit_queue_row_security_stamp() from public;
revoke all on function public.doc_guarded_ranges_row_security_stamp() from public;
revoke all on function public.doc_pending_authors_row_security_stamp() from public;
revoke all on function public.doc_refused_clients_row_security_stamp() from public;
revoke all on function public.doc_retired_clients_row_security_stamp() from public;
revoke all on function public.doc_snapshots_row_security_stamp() from public;
revoke all on function public.doc_updates_row_security_stamp() from public;
revoke all on function public.document_block_texts_row_security_stamp() from public;
revoke all on function public.document_block_versions_row_security_stamp() from public;
revoke all on function public.document_blocks_row_security_stamp() from public;
revoke all on function public.document_edit_notices_row_security_stamp() from public;
revoke all on function public.document_indexed_versions_row_security_stamp() from public;
revoke all on function public.document_search_row_security_stamp() from public;
revoke all on function public.embedding_issue_sources_row_security_stamp() from public;
revoke all on function public.embedding_window_states_row_security_stamp() from public;
revoke all on function public.embeddings_row_security_stamp() from public;
revoke all on function public.event_write_ids_row_security_stamp() from public;
revoke all on function public.events_row_security_stamp() from public;
revoke all on function public.file_text_row_security_stamp() from public;
revoke all on function public.going_events_row_security_stamp() from public;
revoke all on function public.going_plan_landings_row_security_stamp() from public;
revoke all on function public.going_plan_rows_row_security_stamp() from public;
revoke all on function public.going_plans_row_security_stamp() from public;
revoke all on function public.going_request_posts_row_security_stamp() from public;
revoke all on function public.going_request_sources_row_security_stamp() from public;
revoke all on function public.going_requests_row_security_stamp() from public;
revoke all on function public.going_run_events_row_security_stamp() from public;
revoke all on function public.going_run_steps_row_security_stamp() from public;
revoke all on function public.going_runs_row_security_stamp() from public;
revoke all on function public.handoffs_row_security_stamp() from public;
revoke all on function public.issue_components_row_security_stamp() from public;
revoke all on function public.issue_external_links_row_security_stamp() from public;
revoke all on function public.issue_facts_row_security_stamp() from public;
revoke all on function public.issue_filings_row_security_stamp() from public;
revoke all on function public.issue_links_row_security_stamp() from public;
revoke all on function public.issue_role_holders_row_security_stamp() from public;
revoke all on function public.issue_role_session_holders_row_security_stamp() from public;
revoke all on function public.issue_task_progress_rules_row_security_stamp() from public;
revoke all on function public.item_person_mentions_row_security_stamp() from public;
revoke all on function public.kept_delivery_expiries_row_security_stamp() from public;
revoke all on function public.message_block_state_row_security_stamp() from public;
revoke all on function public.message_blocks_row_security_stamp() from public;
revoke all on function public.message_deliveries_row_security_stamp() from public;
revoke all on function public.message_send_request_keys_row_security_stamp() from public;
revoke all on function public.messages_row_security_stamp() from public;
revoke all on function public.outbox_role_copy_expiries_row_security_stamp() from public;
revoke all on function public.post_body_history_row_security_stamp() from public;
revoke all on function public.project_access_changes_row_security_stamp() from public;
revoke all on function public.push_waits_row_security_stamp() from public;
revoke all on function public.reference_excerpt_freshness_row_security_stamp() from public;
revoke all on function public.reference_excerpt_owed_row_security_stamp() from public;
revoke all on function public.request_key_steps_row_security_stamp() from public;
revoke all on function public.request_keys_row_security_stamp() from public;
revoke all on function public.route_roster_row_security_stamp() from public;
revoke all on function public.search_items_row_security_stamp() from public;
revoke all on function public.search_text_versions_row_security_stamp() from public;
revoke all on function public.search_text_versions_spec_row_security_stamp() from public;
revoke all on function public.session_owners_row_security_stamp() from public;
revoke all on function public.session_titles_row_security_stamp() from public;
revoke all on function public.user_agent_pin_row_security_stamp() from public;
revoke all on function public.user_agent_read_row_security_stamp() from public;
revoke all on function public.user_agent_reply_read_row_security_stamp() from public;
revoke all on function public.user_agent_state_row_security_stamp() from public;
revoke all on function public.user_agent_thread_dismissed_row_security_stamp() from public;
revoke all on function public.user_ask_snooze_row_security_stamp() from public;
revoke all on function public.user_document_reads_row_security_stamp() from public;
revoke all on function public.user_issue_state_row_security_stamp() from public;
revoke all on function public.user_threads_row_security_stamp() from public;
revoke all on function public.word_questions_row_security_stamp() from public;
revoke all on function public.write_suggestions_row_security_stamp() from public;
revoke all on function public.agent_sessions_row_security_propagate() from public;
revoke all on function public.artifact_versions_row_security_propagate() from public;
revoke all on function public.artifacts_row_security_propagate() from public;
revoke all on function public.asks_row_security_propagate() from public;
revoke all on function public.check_results_row_security_propagate() from public;
revoke all on function public.comments_row_security_propagate() from public;
revoke all on function public.components_row_security_propagate() from public;
revoke all on function public.definitions_row_security_propagate() from public;
revoke all on function public.events_row_security_propagate() from public;
revoke all on function public.going_plan_rows_row_security_propagate() from public;
revoke all on function public.going_plans_row_security_propagate() from public;
revoke all on function public.going_request_posts_row_security_propagate() from public;
revoke all on function public.going_request_sources_row_security_propagate() from public;
revoke all on function public.going_requests_row_security_propagate() from public;
revoke all on function public.going_runs_row_security_propagate() from public;
revoke all on function public.handoffs_row_security_propagate() from public;
revoke all on function public.messages_row_security_propagate() from public;
revoke all on function public.request_key_steps_row_security_propagate() from public;
revoke all on function public.search_text_versions_row_security_propagate() from public;
revoke all on function public.agent_sessions_first_use() from public;
revoke all on function public.dispatch_lock_going_inputs(uuid, text[], text[], uuid[], uuid[]) from public, dispatch_row_limited;
grant execute on function public.dispatch_lock_going_inputs(uuid, text[], text[], uuid[], uuid[]) to dispatch_app;
-- from 20261229080211_content_row_security.up.sql
revoke all on function public.comment_watermarks_guard() from public;
revoke all on function public.comment_list_marks_guard() from public;
revoke all on function public.comments_watermark() from public;
revoke all on function public.comment_list_mark_below(uuid[]) from public, dispatch_row_limited, dispatch_app;
revoke all on function public.comment_list_mark_document(uuid,text) from public, dispatch_row_limited, dispatch_app;
revoke all on function public.comments_scope_marks() from public, dispatch_row_limited, dispatch_app;
revoke all on function public.asks_scope_marks() from public, dispatch_row_limited, dispatch_app;
revoke all on function public.messages_scope_marks() from public, dispatch_row_limited, dispatch_app;
revoke all on function public.artifacts_scope_marks() from public, dispatch_row_limited, dispatch_app;
revoke all on function public.graph_nodes_scope_marks() from public, dispatch_row_limited, dispatch_app;
revoke all on function public.comment_side_table_watermark() from public;
-- from 20261229080219_content_reader_compat.up.sql
revoke all on function public.block_grammar_owe() from public;
revoke all on function public.item_blocks_owe() from public;
revoke all on function public.search_items_queue_by_id() from public;
revoke all on function public.issues_search_items_queue() from public;
revoke all on function public.messages_search_items_queue() from public;
revoke all on function public.document_search_items_queue() from public;
revoke all on function public.meaning_vectors_owner_changed() from public;
revoke all on function public.search_coverage_count_embeddings() from public;
revoke all on function public.search_coverage_count_rows() from public;
revoke all on function public.search_coverage_artifact_versions_refresh() from public;
revoke all on function public.search_coverage_artifacts_refresh() from public;
revoke all on function public.search_coverage_issue_classes() from public;
revoke all on function public.search_coverage_issues_refresh() from public;
revoke all on function public.comments_watermark() from public;
revoke all on function public.comment_side_table_watermark() from public;
revoke all on function public.comment_list_mark(text, uuid, uuid) from public;
revoke all on function public.events_session_title() from public;
-- from 20261229080220_session_title_writer_provenance.up.sql
revoke all on function public.session_titles_writer_source() from public;
-- from 20261229080221_issue_sessions_owner_maintenance.up.sql
revoke all on function public.recompute_issue_session(text, text) from public;
revoke all on function public.events_issue_sessions_inserted() from public;
revoke all on function public.events_issue_sessions_updated() from public;
revoke all on function public.events_issue_sessions_deleted() from public;
revoke all on function public.events_issue_sessions_truncated() from public;
-- from 20261229080223_retained_document_revisions.up.sql
revoke all on function public.question_document_removal_proof() from public;
revoke all on function public.question_document_revisions_row_security_stamp() from public;
revoke all on function public.question_version_revisions_row_security_stamp() from public;
revoke all on function public.question_owner_revisions_row_security_stamp() from public;
revoke all on function public.artifacts_question_revisions() from public;
revoke all on function public.asks_question_revisions() from public;
revoke all on function public.comments_question_revisions() from public;
-- from 20261229080224_retained_search_maintenance.up.sql
revoke all on function public.search_coverage_issue_refresh(text) from public;
revoke all on function public.search_coverage_issues_row_security_stamp() from public;
-- from 20261229080225_issue_sessions_parent.up.sql
revoke all on function public.recompute_issue_session(text, text) from public;
revoke all on function public.events_issue_sessions_inserted() from public;
revoke all on function public.issue_sessions_row_security_stamp() from public;
-- from 20261229080235_issue_list_and_run_security.up.sql
revoke all on function public.issues_never_appended_row_security_stamp() from public;
revoke all on function public.workflow_run_launch_seals_row_security_stamp() from public;
revoke all on function public.workflow_run_launches_row_security_stamp() from public;
revoke all on function public.workflow_run_reports_row_security_stamp() from public;
-- from 20261229080236_derived_row_trigger_owners.up.sql
revoke all on function public.artifact_deletions_question_revisions() from public;
revoke all on function public.artifact_review_content_sha256_insert() from public;
revoke all on function public.artifact_review_content_sha256_update() from public;
revoke all on function public.artifact_reviews_carries_version() from public;
revoke all on function public.artifact_reviews_event_seq() from public;
revoke all on function public.artifact_versions_document_search() from public;
revoke all on function public.artifact_versions_file_text() from public;
revoke all on function public.artifact_versions_issues_search() from public;
revoke all on function public.artifact_versions_question_revisions() from public;
revoke all on function public.artifact_versions_search_items_queue() from public;
revoke all on function public.artifact_versions_version_count() from public;
revoke all on function public.asks_search_term_queue() from public;
revoke all on function public.asks_written_version() from public;
revoke all on function public.comments_search_term_queue() from public;
revoke all on function public.comments_written_version() from public;
revoke all on function public.document_block_versions_owe() from public;
revoke all on function public.document_blocks_owe_asks_added() from public;
revoke all on function public.document_blocks_owe_asks_gone() from public;
revoke all on function public.document_blocks_owe_asks_moved() from public;
revoke all on function public.document_blocks_question_revisions() from public;
revoke all on function public.document_search_term_queue() from public;
revoke all on function public.embeddings_enqueue_issue() from public;
revoke all on function public.embeddings_enqueue_issue_spec() from public;
revoke all on function public.embeddings_label_project_key() from public;
revoke all on function public.graph_nodes_question_revisions() from public;
revoke all on function public.graph_tuples_question_revisions() from public;
revoke all on function public.issue_facts_changed() from public;
revoke all on function public.issues_search() from public;
revoke all on function public.issues_search_term_queue() from public;
revoke all on function public.legion_observations_current() from public;
revoke all on function public.meaning_vectors_embedding_clear_stmt() from public;
revoke all on function public.meaning_vectors_embedding_insert() from public;
revoke all on function public.meaning_vectors_embedding_update() from public;
revoke all on function public.messages_search_term_queue() from public;
revoke all on function public.project_access_question_revisions() from public;
revoke all on function public.projects_question_revisions() from public;
revoke all on function public.refs_decisions_forms_owe_inserted_message_block_refs() from public;
revoke all on function public.refs_decisions_forms_relay() from public;
revoke all on function public.refs_forms_owe_deleted_ask_block_refs() from public;
revoke all on function public.refs_forms_owe_deleted_block_refs() from public;
revoke all on function public.refs_forms_owe_deleted_comment_block_refs() from public;
revoke all on function public.refs_forms_owe_deleted_message_block_refs() from public;
revoke all on function public.refs_one_source_relay() from public;
revoke all on function public.refs_result_forms_relay() from public;
revoke all on function public.refs_store_forms_relay() from public;
revoke all on function public.sync_route_roster_session_projects() from public;
revoke all on function public.task_progress_owe() from public;
revoke all on function public.user_agent_thread_dismissed_clear() from public;
revoke all on function public.user_threads_ask() from public;
revoke all on function public.user_threads_comment() from public;
revoke all on function public.user_threads_message() from public;
revoke all on function public.comment_list_mark_scope(uuid[]) from public;
-- from 20261229080241_queue_trigger_owners.up.sql
revoke execute on function public.refs_forms_owe() from public;
revoke execute on function public.refs_forms_owe_version() from public;
revoke execute on function public.refs_forms_owe_deleted() from public;
revoke execute on function public.refs_grammar_owe() from public;
revoke execute on function public.refs_grammar_owe_version() from public;
revoke execute on function public.refs_grammar_owe_ask_scope() from public;
revoke execute on function public.refs_decisions_forms_owe_inserted_block_refs() from public;
revoke execute on function public.refs_decisions_forms_owe_inserted_comment_block_refs() from public;
revoke execute on function public.refs_decisions_forms_owe_inserted_ask_block_refs() from public;
-- from 20261229080300_role_holder_revision_keys.up.sql
revoke all on function public.issue_role_holder_revisions_row_security_stamp() from public;
-- from 20261229080301_search_records_row_security.up.sql
revoke all on function public.dispatch_stamp_search_record() from public;
revoke all on function public.dispatch_stamp_search_opened_hit() from public;
revoke all on function public.dispatch_search_record_changes() from public;
-- from 20261229080305_error_author_unmarked.up.sql
revoke all on function public.comment_side_table_watermark() from public;
-- from 20261229080306_doc_room_state_keys.up.sql
revoke all on function public.doc_room_state_row_security_stamp() from public;
revoke all on function public.artifacts_row_security_propagate() from public;
-- from 20261229092756_baseline.up.sql
REVOKE ALL ON FUNCTION public.issues_priority_members_delete() FROM PUBLIC;
REVOKE ALL ON FUNCTION public.issues_priority_members_fields() FROM PUBLIC;
REVOKE ALL ON FUNCTION public.issues_priority_members_pair() FROM PUBLIC;
REVOKE ALL ON FUNCTION public.issues_priority_members_rank() FROM PUBLIC;
REVOKE ALL ON FUNCTION public.issues_priority_members_recompute() FROM PUBLIC;
REVOKE ALL ON FUNCTION public.priority_members_event_hour() FROM PUBLIC;
REVOKE ALL ON FUNCTION public.priority_members_lock() FROM PUBLIC;
REVOKE ALL ON FUNCTION public.priority_members_lock_shared() FROM PUBLIC;
REVOKE ALL ON FUNCTION public.priority_members_mark_exclusive() FROM PUBLIC;
REVOKE ALL ON FUNCTION public.priority_members_recompute(p_root_keys text[], p_priority_id text, p_include_descendants boolean) FROM PUBLIC;
REVOKE ALL ON FUNCTION public.priority_members_trigger_lock(p_function text, p_exclusive boolean) FROM PUBLIC;
REVOKE ALL ON FUNCTION public.priority_tuples_priority_members_recompute() FROM PUBLIC;
-- from 20261229151922_file_text_search_items_queue.up.sql
revoke all on function public.file_text_search_items_queue() from public;
-- from 20261230065220_document_blocks_owe_asks_owner.up.sql
revoke all on function public.document_blocks_owe_asks_added() from public;
revoke all on function public.document_blocks_owe_asks_gone() from public;
revoke all on function public.document_blocks_owe_asks_moved() from public;
-- from 20261230094000_search_upkeep_trigger_functions_closed.up.sql
revoke execute on function public.search_upkeep_artifact_versions_mark() from public;
revoke execute on function public.search_upkeep_artifacts_mark() from public;
revoke execute on function public.search_upkeep_count_rows() from public;
revoke execute on function public.search_upkeep_embedding_rows() from public;
revoke execute on function public.search_upkeep_issues_mark() from public;
revoke execute on function public.search_upkeep_off() from public;
revoke execute on function public.search_upkeep_preserve_truncated_markdown() from public;
revoke execute on function public.search_upkeep_queue_truncate_refused() from public;
revoke execute on function public.search_upkeep_truncated() from public;
-- from 20261230165500_node_changed_event_keys.up.sql
revoke all on function public.events_row_security_stamp() from public;
`
	fileRoles   = `-- The roles that a Dispatch server's migrations make and then name. pg_dump writes no role, but the
-- dump's rows of schema_migrations say that the migration that made one has run, so no migration
-- makes it again on the server that takes the dump. That server needs dispatch_app before the
-- restore reaches a row policy, and dispatch_reader before a later migration grants to it.
do $$
begin
  if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_app') then
    create role dispatch_app nologin nobypassrls noinherit;
  end if;
exception when duplicate_object or unique_violation then null;
end
$$;

do $$
begin
  if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_row_limited') then
    create role dispatch_row_limited nologin;
  end if;
exception when duplicate_object or unique_violation then null;
end
$$;

do $$
begin
  if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    create role dispatch_reader nologin;
  end if;
exception when duplicate_object or unique_violation then null;
end
$$;

do $$
begin
  if not pg_catalog.pg_has_role(current_user, 'dispatch_app', 'SET') then
    grant dispatch_app to current_user with set true, inherit false;
  end if;
end
$$;
`
)

// A throwaway trial: January's migrations, a dump, a restore without rights, the rights file, and the migrations of this tree.
func TestTryTheRightsFile(t *testing.T) {
	t.Cleanup(func() { t.Error("TRY a passed test prints nothing, so this one ends red") })
	ctx := context.Background()
	home := storetest.Empty(t)
	admin, err := pgx.Connect(ctx, home)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = admin.Close(ctx) }()
	do := func(conn *pgx.Conn, sql string) {
		t.Helper()
		if _, err := conn.Exec(ctx, sql); err != nil {
			t.Fatalf("TRY %.120s: %v", sql, err)
		}
	}
	roles := []string{"dispatch_open", "dispatch_app", "dispatch_row_limited", "dispatch_reader"}
	dropRoles := func() {
		t.Helper()
		for _, role := range roles {
			do(admin, "drop role if exists "+role)
		}
	}
	hasOpen := func() (held bool) {
		t.Helper()
		if err := admin.QueryRow(ctx, `select to_regrole('dispatch_open') is not null`).Scan(&held); err != nil {
			t.Fatal(err)
		}
		return held
	}
	var held int
	if err := admin.QueryRow(ctx, `select count(*) from pg_roles where rolname = any($1)`, roles).Scan(&held); err != nil {
		t.Fatal(err)
	}
	t.Logf("TRY the server holds %d of the four roles at the start", held)
	tryFreeRoles(t, admin, home, roles)
	dropRoles()
	do(admin, `create role rig login password 'rig' createrole createdb`)

	extensions := map[string]bool{}
	files, err := fs.Glob(store.Migrations(), "migrations/*.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	creates := regexp.MustCompile(`(?im)^\s*create extension (?:if not exists )?"?([a-z_]+)"?`)
	for _, name := range files {
		text, err := fs.ReadFile(store.Migrations(), name)
		if err != nil {
			t.Fatal(err)
		}
		for _, found := range creates.FindAllSubmatch(text, -1) {
			extensions[string(found[1])] = true
		}
	}
	at := func(database, user string) string {
		u, err := url.Parse(home)
		if err != nil {
			t.Fatal("the server's address does not parse")
		}
		u.Path = "/" + database
		if user != "" {
			u.User = url.UserPassword(user, "rig")
		}
		return u.String()
	}
	// The owner is no superuser, as on Cloud SQL, where that login may still create these extensions.
	create := func(database string) {
		t.Helper()
		do(admin, "create database "+database+" owner rig template template0")
		conn, err := pgx.Connect(ctx, at(database, ""))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = conn.Close(ctx) }()
		for name := range extensions {
			do(conn, "create extension if not exists "+name)
		}
	}
	january := map[int]bool{}
	for _, line := range strings.Fields(fileJanuary) {
		version, err := strconv.Atoi(line)
		if err != nil {
			t.Fatal(err)
		}
		january[version] = true
	}
	migrate := func(database string, selected func(int) bool) (int, time.Duration, error) {
		t.Helper()
		opened, err := store.Open(ctx, at(database, "rig"))
		if err != nil {
			t.Fatal(err)
		}
		defer opened.Pool.Close()
		began := time.Now()
		applied, err := opened.MigrateLoaded(ctx, store.EmbeddedMigrations, selected)
		return len(applied), time.Since(began).Round(time.Millisecond), err
	}
	everything := func(version int) bool { return version <= math.MaxInt }
	onPath := func(program string) bool { _, err := exec.LookPath(program); return err == nil }
	bin := ""
	if found, _ := filepath.Glob("/usr/lib/postgresql/*/bin"); len(found) > 0 && !onPath("pg_restore") {
		slices.Sort(found)
		bin = found[len(found)-1] + "/"
	}
	client := func(database, program string, args ...string) (string, error) {
		cmd := exec.Command(bin+program, append([]string{"--dbname=" + at(database, "rig")}, args...)...)
		cmd.Env = os.Environ()
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	rights := func(database string) map[string]string {
		t.Helper()
		conn, err := pgx.Connect(ctx, at(database, ""))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = conn.Close(ctx) }()
		rows, err := conn.Query(ctx, `
			select 'function ' || p.oid::regprocedure, coalesce(array_to_string(array(select a::text from unnest(p.proacl) a order by 1), ' '), 'default')
			  from pg_proc p where p.pronamespace = 'public'::regnamespace and not exists (select from pg_depend d where d.objid = p.oid and d.deptype = 'e')
			union all
			select 'table ' || c.relname, coalesce(array_to_string(array(select a::text from unnest(c.relacl) a order by 1), ' '), 'default')
			  from pg_class c where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p', 'v', 'm', 'S')`)
		if err != nil {
			t.Fatal(err)
		}
		held := map[string]string{}
		var name, acl string
		if _, err := pgx.ForEachRow(rows, []any{&name, &acl}, func() error { held[name] = acl; return nil }); err != nil {
			t.Fatal(err)
		}
		return held
	}
	compare := func(when string, is, want map[string]string) {
		t.Helper()
		var lines []string
		counts := map[string]int{}
		for name, acl := range want {
			if is[name] != acl {
				counts[strings.Fields(name)[0]]++
				lines = append(lines, fmt.Sprintf("%s: is %q, want %q", name, is[name], acl))
			}
		}
		slices.Sort(lines)
		t.Logf("TRY %s: of %d, other rights than a straight server: %v", when, len(want), counts)
		for i, line := range lines {
			if i < 40 {
				t.Logf("TRY   %.300s", line)
			}
		}
	}

	create("rights_a")
	n, took, err := migrate("rights_a", func(version int) bool { return january[version] })
	t.Logf("TRY step 1: January's server, %d of %d migrations in %s, role dispatch_open %v: %v", n, len(january), took, hasOpen(), err)
	if err != nil {
		t.Fatal("TRY step 1 failed")
	}
	januaryRights := rights("rights_a")
	dump := filepath.Join(t.TempDir(), "a.dump")
	if out, err := client("rights_a", "pg_dump", "--format=custom", "--file="+dump); err != nil {
		t.Fatalf("TRY step 2, the dump: %v\n%s", err, out)
	}
	do(admin, "drop database rights_a")
	dropRoles()

	for _, with := range []bool{false, true} {
		database := fmt.Sprintf("rights_b_%v", with)
		create(database)
		if out, err := client(database, "psql", "-X", "-q", "-v", "ON_ERROR_STOP=1", "-c", fileRoles); err != nil {
			t.Fatalf("TRY the roles: %v\n%s", err, out)
		}
		if out, err := client(database, "pg_restore", "--no-owner", "--no-privileges", "--no-comments", "--exit-on-error", dump); err != nil {
			t.Fatalf("TRY step 2, the restore: %v\n%s", err, out)
		}
		compare(fmt.Sprintf("after the restore (rights file %v), against January's server", with), rights(database), januaryRights)
		if with {
			file := filepath.Join(t.TempDir(), "rights.sql")
			if err := os.WriteFile(file, []byte(fileRights), 0o600); err != nil {
				t.Fatal(err)
			}
			began := time.Now()
			out, err := client(database, "psql", "-X", "-v", "VERBOSITY=verbose", "-f", file)
			took := time.Since(began).Round(time.Millisecond)
			kinds, refused := map[string]int{}, regexp.MustCompile(`ERROR:  ([0-9A-Z]{5}): (.*)`).FindAllStringSubmatch(out, -1)
			for _, found := range refused {
				kinds[found[1]]++
			}
			t.Logf("TRY step 3: the rights file in %s, %d refusals, by kind %v: %v", took, len(refused), kinds, err)
			for i, found := range refused {
				if i < 30 {
					t.Logf("TRY   %s %.200s", found[1], found[2])
				}
			}
			compare("after the rights file, against January's server", rights(database), januaryRights)
		}
		n, took, err := migrate(database, everything)
		var refusal *pgconn.PgError
		code := ""
		if errors.As(err, &refusal) {
			code = refusal.Code
		}
		t.Logf("TRY step 4 (rights file %v): %d of %d migrations more in %s, role dispatch_open %v, SQLSTATE %q: %v", with, n, len(files)-len(january), took, hasOpen(), code, err)
		if with && (err != nil || !hasOpen()) {
			t.Error("TRY step 4 did not pass")
		}
		if !with {
			do(admin, "drop database "+database)
			dropRoles()
		}
	}
	create("rights_d")
	if _, took, err := migrate("rights_d", everything); err != nil {
		t.Logf("TRY the straight server failed after %s: %v", took, err)
	} else {
		compare("after step 4, against a server migrated straight", rights("rights_b_true"), rights("rights_d"))
	}
	do(admin, "drop database rights_b_true")
	do(admin, "drop database rights_d")
	dropRoles()
	do(admin, "drop role rig")
}

// tryFreeRoles takes away what the test server's other databases hang on the roles: this trial has the server to itself.
func tryFreeRoles(t *testing.T, admin *pgx.Conn, home string, roles []string) {
	t.Helper()
	ctx := context.Background()
	rows, err := admin.Query(ctx, `select distinct d.datname from pg_shdepend s
		join pg_database d on d.oid = s.dbid or (s.dbid = 0 and s.classid = 'pg_database'::regclass and d.oid = s.objid)
		where s.refclassid = 'pg_authid'::regclass and s.refobjid in (select oid from pg_roles where rolname = any($1)) and d.datname <> current_database()`, roles)
	if err != nil {
		t.Fatal(err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("TRY databases of the test server that hang on the roles: %v", names)
	for _, name := range names {
		if name == "postgres" || name == "template1" {
			u, err := url.Parse(home)
			if err != nil {
				t.Fatal("the server's address does not parse")
			}
			u.Path = "/" + name
			conn, err := pgx.Connect(ctx, u.String())
			if err != nil {
				t.Fatal(err)
			}
			for _, role := range roles {
				if _, err := conn.Exec(ctx, "drop owned by "+role+" cascade"); err != nil {
					t.Logf("TRY %s: drop owned by %s: %v", name, role, err)
				}
			}
			_ = conn.Close(ctx)
			continue
		}
		quoted := pgx.Identifier{name}.Sanitize()
		for _, sql := range []string{"alter database " + quoted + " is_template false", "drop database " + quoted + " with (force)"} {
			if _, err := admin.Exec(ctx, sql); err != nil {
				t.Fatalf("TRY %s: %v", sql, err)
			}
		}
	}
}
