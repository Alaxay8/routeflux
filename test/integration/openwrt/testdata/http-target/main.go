// This binary serves local integration fixtures inside the disposable guest.
package main

import (
	"flag"
	"log"
	"net/http"
	"time"
)

func main() {
	listen := flag.String("listen", "127.0.0.1:18080", "listen address")
	root := flag.String("root", "/etc/routeflux-audit/www", "fixture directory")
	flag.Parse()
	server := &http.Server{Addr: *listen, Handler: http.FileServer(http.Dir(*root)), ReadHeaderTimeout: 5 * time.Second, WriteTimeout: 10 * time.Second, IdleTimeout: time.Minute}
	log.Fatal(server.ListenAndServe())
}
