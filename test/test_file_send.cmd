curl -X POST http://localhost:28080/api/file/send ^
  -H "Content-Type: application/json" ^
  -H "Authorization: Bearer uuycbFZL6AhzPgx06LG0lyqUzYvpTYBzVGXUwbJhrSbTFQOXB3dDShK8615B" ^
  -H "lang: ru" ^
  -d "{\"filepath\":\"C:\\exchange\\xlsx\\mil.xlsx\",\"request\":\"http://localhost:3441/api/pullfiles/upload-file\"}"

rem  -H "tenant: my-tenant" ^
