# generate
( cd src )
# build
CGO_ENABLED=1 go build -tags console -o filepicker-console.bin ./src
