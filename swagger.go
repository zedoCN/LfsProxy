package main

import (
	_ "embed"
	"net/http"

	swaggerFiles "github.com/swaggo/files/v2"
)

//go:embed openapi.json
var openAPI []byte

func mountSwagger(mux *http.ServeMux) {
	mux.HandleFunc("GET /swagger", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "swagger/")
		w.WriteHeader(http.StatusTemporaryRedirect)
	})
	mux.HandleFunc("GET /swagger/v1/swagger.json", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(openAPI)
	})
	mux.HandleFunc("GET /swagger/swagger-initializer.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript")
		_, _ = w.Write([]byte(`window.onload = () => SwaggerUIBundle({url: "./v1/swagger.json", dom_id: "#swagger-ui", validatorUrl: null});`))
	})
	mux.Handle("GET /swagger/", http.StripPrefix("/swagger/", http.FileServerFS(swaggerFiles.FS)))
}
