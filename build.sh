# generate
( cd src )
# build
CGO_ENABLED=1 go build -o filepicker.bin ./src
