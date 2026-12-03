curl -X POST http://127.0.0.1:28080/api/schedules/patch ^
-H "Content-Type: application/json" ^
-H "Authorization: Bearer 6f6djrIEgINEf8Sfj3xiJKMarnEeQef6c6MdpNhMK2rW440AWurxBeoxglUV" ^
-d "{\"request\":\"http://localhost:3441/api/basesize\",\"schedule\":{\"id\":1, \"autoload\":false, \"plan\":{\"schedule\":[\"12 12 * * *\"],\"startTime\":\"15:00\",\"type\":\"daily\"}}}"
