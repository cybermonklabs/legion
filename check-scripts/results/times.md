# Times of the lists, median in ms, before > after

Before is the merge base 81aa4dd5281e. Servers, database and browser shared one pod of 3 CPUs.

## Full series, five runs each, web app of 08732fa3c0

A later run wrote over the raw data of this series, and its printed output is gone too. Eight rows are also in the pull request's body. The rows "project, open", "project, default order" and "project, with done" are noted from memory of the output.

|List|First row|All rows|
|---|---|---|
|project, open|1251 > 1307|1251 > 1783|
|project, default order|1264 > 1252|1264 > 1698|
|project, with done|1293 > 1265|1297 > 1770|
|done view, filtered|1152 > 1179|1152 > 1179|
|done view, tenth page|1155 > 1092|1156 > 1093|
|priority|1397 > 1340|1398 > 1760|
|repairs, no priority|1151 > 1111|1151 > 1346|
|repairs, backlog|1105 > 1157|1105 > 1312|
|pinned issues|772 > 902|772 > 902|
|board|969 > 942|1175 > 1171|
|document table|1903 > 1832|1904 > 1832|

The pinned issues again with nine runs: 750 > 806.

## Project, open issues: every series of this morning

Raw data or a log was kept for 6848c4996b, ee46e03e12 and the five runs at 177570026d. The seven runs at 177570026d are in the pull request's body. The series at fd07a466e0, e6d6e0c5fb and 08732fa3c0 are noted from memory of the output.

|Web app|Runs|First row|All rows|
|---|---|---|---|
|6848c4996b|3|1209 > 1218|1209 > 1788|
|fd07a466e0|5|1164 > 1170|1164 > 1623|
|ee46e03e12|5|1352 > 1360|1353 > 1859|
|e6d6e0c5fb|5|1302 > 1223|1303 > 1696|
|08732fa3c0|5|1251 > 1307|1251 > 1783|
|177570026d|7|1251 > 1238|1252 > 1674|
|177570026d|5|1263 > 1220|1263 > 1675|

One more series at e6d6e0c5fb gave 1815 > 2584 for all rows. A formatter ran beside it, so I stopped it.

## Other series at 177570026d, seven runs

|List|First row|All rows|
|---|---|---|
|project, default order|1291 > 1178|1291 > 1649|
|project, with done|1261 > 1174|1440 > 1643|
