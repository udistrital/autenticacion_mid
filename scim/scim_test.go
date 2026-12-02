package scim

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/udistrital/autenticacion_mid/models"
)

// fakeIS inicia un IS falso que entrega el token "t" y atiende con mux las
// peticiones hechas con él, hasta que termine la prueba.
func fakeIS(t *testing.T, mux *http.ServeMux) *httptest.Server {
	t.Helper()
	raiz := http.NewServeMux()
	raiz.HandleFunc("POST /oauth2/token", func(w http.ResponseWriter, r *http.Request) {
		responderJSON(t, w, map[string]any{"access_token": "t", "expires_in": 3600})
	})
	raiz.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer t" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		mux.ServeHTTP(w, r)
	})
	srv := httptest.NewServer(raiz)
	t.Cleanup(srv.Close)
	usarIS(t, srv.URL)
	tokenMu.Lock()
	credentials = &clientCredentials{ClientID: "id", ClientSecret: "secret"}
	token = ""
	tokenMu.Unlock()
	return srv
}

// fakeUsuariosIS inicia un IS falso que responde búsquedas de usuarios.
// usuarios asocia cada ID con su nombre de usuario, que se compara sin distinguir
// mayúsculas; filtros asocia los demás filtros con los IDs que coinciden.
func fakeUsuariosIS(t *testing.T, usuarios map[string]string, filtros map[string][]string) {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /scim2/Users", func(w http.ResponseWriter, r *http.Request) {
		filter := r.URL.Query().Get("filter")
		valor := strings.Trim(filter[strings.Index(filter, `"`):], `"`)
		var ids []string
		if !strings.HasPrefix(filter, attrUserName) {
			ids = filtros[filter]
		} else {
			for id, nombre := range usuarios {
				if strings.EqualFold(nombre, valor) {
					ids = append(ids, id)
				}
			}
		}
		var res []map[string]any
		for _, id := range ids {
			// familyName es el nombre de usuario, para saber qué cuenta se devolvió.
			res = append(res, map[string]any{"id": id, "userName": usuarios[id], "name": map[string]string{"familyName": usuarios[id]}})
		}
		responderJSON(t, w, map[string]any{"totalResults": len(res), "Resources": res})
	})
	fakeIS(t, mux)
}

// TestGetGruposUsuarioDesempateToken comprueba que si varias cuentas comparten
// un correo se usa la del token.
func TestGetGruposUsuarioDesempateToken(t *testing.T) {
	fakeUsuariosIS(t,
		map[string]string{"9ef63ad4-0000-4000-8000-000000000001": "ana", "9ef63ad4-0000-4000-8000-000000000002": "ana.old", "u3": "otro"},
		map[string][]string{`emails eq "ana@gmail.com"`: {"9ef63ad4-0000-4000-8000-000000000001", "9ef63ad4-0000-4000-8000-000000000002"}})

	elegido := func(sub string) string {
		ctx := context.Background()
		if sub != "" {
			ctx = context.WithValue(ctx, auditoriaUserKey, sub)
		}
		u, err := GetGruposUsuario(ctx, "ana@gmail.com")
		require.NoError(t, err, "sub %q", sub)
		if u == nil {
			return ""
		}
		return u.FamilyName
	}

	for sub, want := range map[string]string{
		"9ef63ad4-0000-4000-8000-000000000002": "ana.old", // el ID de la cuenta
		"ANA":                                  "ana",     // el nombre de usuario, sin importar mayúsculas
		"ana@carbon.super":                     "ana",     // el nombre de usuario con el tenant
		"PRIMARY/ana.old@carbon.super":         "ana.old", // el nombre de usuario con el user store y el tenant
		"otro":                                 "",        // la cuenta de otro usuario
		"f0f0f0f0-federated-login":             "",        // un inicio de sesión federado
		"":                                     "",        // sin usuario, p. ej. un token client_credentials
	} {
		assert.Equal(t, want, elegido(sub), "sub %q", sub)
	}
}

// TestGetGruposUsuarioDesempateCorreo comprueba que si el token no es de
// ninguna cuenta, se usa la del nombre de usuario del correo.
func TestGetGruposUsuarioDesempateCorreo(t *testing.T) {
	usarDominio(t, "ejemplo.edu.co")
	cuentas := map[string][]map[string]any{
		// La cuenta propia y otra sin documento.
		"cdbarragang@ejemplo.edu.co": {
			{"id": "u1", "userName": "CBG"},
			{"id": "u2", "userName": "cdbarragang", customSchema: map[string]string{"documento": "100"}},
		},
		// Ninguna sigue la convención.
		"ana@ejemplo.edu.co": {
			{"id": "u3", "userName": "ana1", customSchema: map[string]string{"documento": "200"}},
			{"id": "u4", "userName": "ana2", customSchema: map[string]string{"documento": "200"}},
		},
		// Correo no institucional.
		"luis@gmail.com": {
			{"id": "u5", "userName": "luis", customSchema: map[string]string{"documento": "300"}},
			{"id": "u6", "userName": "luis2", customSchema: map[string]string{"documento": "300"}},
		},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /scim2/Users", func(w http.ResponseWriter, r *http.Request) {
		filter := r.URL.Query().Get("filter")
		res := cuentas[strings.Trim(filter[strings.Index(filter, `"`):], `"`)]
		responderJSON(t, w, map[string]any{"totalResults": len(res), "Resources": res})
	})
	fakeIS(t, mux)

	federado := context.WithValue(context.Background(), auditoriaUserKey, "f0f0f0f0-federated-login")
	for _, ctx := range []context.Context{federado, context.Background()} {
		u, err := GetGruposUsuario(ctx, "cdbarragang@ejemplo.edu.co")
		require.NoError(t, err)
		require.NotNil(t, u)
		assert.Equal(t, "u2", u.ID)

		for _, correo := range []string{"ana@ejemplo.edu.co", "luis@gmail.com"} {
			u, err = GetGruposUsuario(ctx, correo)
			require.NoError(t, err)
			assert.Nil(t, u, correo)
		}
	}

	// El token tiene prioridad.
	u, err := GetGruposUsuario(context.WithValue(context.Background(), auditoriaUserKey, "u1"), "cdbarragang@ejemplo.edu.co")
	require.NoError(t, err)
	require.NotNil(t, u)
	assert.Equal(t, "u1", u.ID)
}

// TestGetGruposUsuarioSinCorreo comprueba que un correo institucional sin cuenta
// usa la del nombre de usuario.
func TestGetGruposUsuarioSinCorreo(t *testing.T) {
	// Solo luis@ejemplo.edu.co está en una cuenta.
	fakeUsuariosIS(t,
		map[string]string{"u1": "ijrianoa", "u2": "luis"},
		map[string][]string{`emails eq "luis@ejemplo.edu.co"`: {"u2"}})

	casos := []struct {
		nombre  string
		dominio string
		correo  string
		cuenta  string // "" si no se encuentra
		email   string // el correo de la respuesta
	}{
		{"cuenta del nombre de usuario", "ejemplo.edu.co", "ijrianoa@ejemplo.edu.co", "ijrianoa", "ijrianoa@ejemplo.edu.co"},
		{"sin distinguir mayúsculas", "ejemplo.edu.co", "IJRianoa@Ejemplo.edu.co", "ijrianoa", "IJRianoa@Ejemplo.edu.co"},
		{"una cuenta tiene el correo", "ejemplo.edu.co", "luis@ejemplo.edu.co", "luis", ""},
		{"ninguna cuenta", "ejemplo.edu.co", "nadie@ejemplo.edu.co", "", ""},
		{"correo no institucional", "ejemplo.edu.co", "ijrianoa@gmail.com", "", ""},
		{"otro dominio", "ejemplo.edu.co", "ijrianoa@otro.edu.co", "", ""},
		{"sin dominio configurado", "", "ijrianoa@ejemplo.edu.co", "", ""},
	}
	for _, c := range casos {
		t.Run(c.nombre, func(t *testing.T) {
			usarDominio(t, c.dominio)

			u, err := GetGruposUsuario(context.Background(), c.correo)
			require.NoError(t, err)
			if c.cuenta == "" {
				assert.Nil(t, u)
				return
			}
			require.NotNil(t, u)
			assert.Equal(t, c.cuenta, u.UserName)
			assert.Equal(t, c.email, u.Email)
		})
	}
}

func TestGetCuentaByEmailUsername(t *testing.T) {
	usarDominio(t, "ejemplo.edu.co")
	cuenta := func(nombre, documento string) scimUser {
		var u scimUser
		u.UserName = nombre
		u.Custom.Documento = documento
		return u
	}
	for _, c := range []struct {
		nombre   string
		correo   string
		usuarios []scimUser
		want     string
	}{
		{"la convención con documento", "ana@ejemplo.edu.co", []scimUser{cuenta("ANA2", "1"), cuenta("Ana", "1")}, "Ana"},
		{"sin documento", "ana@ejemplo.edu.co", []scimUser{cuenta("ana", ""), cuenta("ana2", "1")}, ""},
		{"ninguna sigue la convención", "ana@ejemplo.edu.co", []scimUser{cuenta("ana1", "1"), cuenta("ana2", "1")}, ""},
		{"dos siguen la convención", "ana@ejemplo.edu.co", []scimUser{cuenta("ana", "1"), cuenta("ANA", "2")}, ""},
		{"correo institucional en mayúsculas", "Ana@Ejemplo.edu.co", []scimUser{cuenta("ana", "1"), cuenta("ana2", "1")}, "ana"},
		{"correo no institucional", "ana@gmail.com", []scimUser{cuenta("ana", "1"), cuenta("ana2", "1")}, ""},
		{"subdominio", "ana@correo.ejemplo.edu.co", []scimUser{cuenta("ana", "1"), cuenta("ana2", "1")}, ""},
		{"solo el dominio", "@ejemplo.edu.co", []scimUser{cuenta("", "1")}, ""},
		{"no es un correo", "ana", []scimUser{cuenta("ana", "1")}, ""},
	} {
		got := ""
		if u := getCuentaByEmailUsername(c.correo, c.usuarios); u != nil {
			got = u.UserName
		}
		assert.Equal(t, c.want, got, c.nombre)
	}

	usarDominio(t, "")
	assert.Nil(t, getCuentaByEmailUsername("ana@ejemplo.edu.co", []scimUser{cuenta("ana", "1")}), "sin dominio configurado")
}

func TestGetInfoByDocumento(t *testing.T) {
	fakeUsuariosIS(t,
		map[string]string{"u1": "ana", "u2": "dup1", "u3": "dup2"},
		map[string][]string{
			customSchema + `:documento eq "100"`: {"u1"},
			customSchema + `:documento eq "200"`: {"u2", "u3"},
		})

	for documento, want := range map[string]string{
		"100": "ana", // una sola cuenta
		"200": "",    // varias cuentas
		"300": "",    // ninguna cuenta
	} {
		u, err := GetInfoByDocumento(context.Background(), documento)
		require.NoError(t, err, "documento %s", documento)
		got := ""
		if u != nil {
			got = u.FamilyName
		}
		assert.Equal(t, want, got, "documento %s", documento)
	}
}

// parcheGrupo es un PATCH que recibió fakeGruposIS.
type parcheGrupo struct {
	grupo string
	body  map[string]any
}

// fakeGruposIS inicia un IS falso con los grupos GRUPO (ID g1) y
// GRUPO_CON_ROLES (ID g2, con el rol ROL), y registra los PATCH que recibe.
func fakeGruposIS(t *testing.T) *parcheGrupo {
	t.Helper()
	parche := &parcheGrupo{}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /scim2/Groups", func(w http.ResponseWriter, r *http.Request) {
		var res []map[string]any
		switch r.URL.Query().Get("filter") {
		case `displayName eq "GRUPO"`:
			res = append(res, map[string]any{"id": "g1", "displayName": "GRUPO"})
		case `displayName eq "GRUPO_CON_ROLES"`:
			res = append(res, map[string]any{"id": "g2", "displayName": "GRUPO_CON_ROLES",
				"roles": []map[string]any{{"display": "ROL", "audienceType": "organization"}}})
		}
		responderJSON(t, w, map[string]any{"totalResults": len(res), "Resources": res})
	})
	mux.HandleFunc("PATCH /scim2/Groups/{id}", func(w http.ResponseWriter, r *http.Request) {
		parche.grupo = r.PathValue("id")
		if err := json.NewDecoder(r.Body).Decode(&parche.body); err != nil {
			t.Errorf("cuerpo del PATCH: %v", err)
		}
		responderJSON(t, w, map[string]any{"id": parche.grupo})
	})
	fakeIS(t, mux)
	return parche
}

// operacion devuelve la operación del PATCH, y hace fallar la prueba si el PATCH
// no fue a g1 o no tiene una sola operación.
func (p *parcheGrupo) operacion(t *testing.T) map[string]any {
	t.Helper()
	assert.Equal(t, "g1", p.grupo)
	ops, _ := p.body["Operations"].([]any)
	require.Len(t, ops, 1, "operaciones del PATCH: %v", p.body)
	return ops[0].(map[string]any)
}

func TestAgregarUsuarioGrupo(t *testing.T) {
	parche := fakeGruposIS(t)

	usuario := &Usuario{ID: "u1", UserName: "ana"}
	require.NoError(t, AgregarUsuarioGrupo(context.Background(), usuario, "GRUPO"))
	assert.Equal(t, map[string]any{
		"op":    "add",
		"value": map[string]any{"members": []any{map[string]any{"value": "u1", "display": "ana"}}},
	}, parche.operacion(t))

	assert.ErrorIs(t, AgregarUsuarioGrupo(context.Background(), usuario, "NO_EXISTE"), ErrGrupoNoExiste)
}

func TestQuitarUsuarioGrupo(t *testing.T) {
	parche := fakeGruposIS(t)

	require.NoError(t, QuitarUsuarioGrupo(context.Background(), "u1", "GRUPO"))
	assert.Equal(t, map[string]any{
		"op":   "remove",
		"path": `members[value eq "u1"]`,
	}, parche.operacion(t))

	assert.ErrorIs(t, QuitarUsuarioGrupo(context.Background(), "u1", "NO_EXISTE"), ErrGrupoNoExiste)
}

func TestGrupoConRoles(t *testing.T) {
	fakeGruposIS(t)

	conRoles, err := GrupoConRoles(context.Background(), "GRUPO_CON_ROLES")
	require.NoError(t, err)
	assert.True(t, conRoles)

	conRoles, err = GrupoConRoles(context.Background(), "GRUPO")
	require.NoError(t, err)
	assert.False(t, conRoles)

	_, err = GrupoConRoles(context.Background(), "NO_EXISTE")
	assert.ErrorIs(t, err, ErrGrupoNoExiste)
}

func TestClientCredentialsRequest(t *testing.T) {
	good := base64.StdEncoding.EncodeToString([]byte("cliente:secreto"))
	var scope string
	mux := http.NewServeMux()
	mux.HandleFunc("POST /oauth2/token", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Errorf("formulario del token: %v", err)
		}
		scope = r.PostForm.Get("scope")
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("Authorization") != "Basic "+good || r.PostForm.Get("grant_type") != "client_credentials" {
			w.WriteHeader(http.StatusUnauthorized)
			responderJSON(t, w, json.RawMessage(`{"error":"invalid_client","error_description":"A valid OAuth client could not be found"}`))
			return
		}
		responderJSON(t, w, json.RawMessage(`{"access_token":"tok","scope":"default","token_type":"Bearer","expires_in":3600}`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	usarIS(t, srv.URL)
	ctx := context.Background()

	res, err := ClientCredentialsRequest(ctx, "cliente", "secreto", "")
	require.NoError(t, err)
	assert.Equal(t, models.ClientCredentialsResponse{AccessToken: "tok", ExpiresIn: 3600, Scope: "default", TokenType: "Bearer"}, res)
	assert.Empty(t, scope)

	_, err = ClientCredentialsRequest(ctx, "cliente", "secreto", "a b")
	require.NoError(t, err)
	assert.Equal(t, "a b", scope)

	res, err = ClientCredentialsRequest(ctx, "cliente", "otro", "")
	assert.Error(t, err)
	assert.Empty(t, res.AccessToken)
}

func TestCallWSO2ISErrorDetail(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("PATCH /scim2/Groups/g1", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		responderJSON(t, w, json.RawMessage(`{"schemas":["urn:ietf:params:scim:api:messages:2.0:Error"],"detail":"falta el display","status":"400"}`))
	})
	srv := fakeIS(t, mux)

	err := callWSO2IS(context.Background(), http.MethodPatch, srv.URL+"/scim2/Groups/g1", map[string]any{}, nil)
	require.Error(t, err)
	assert.ErrorContains(t, err, "IS respondió HTTP 400: ")
	assert.ErrorContains(t, err, `"detail":"falta el display"`)
}

// TestCallWSO2ISReintento comprueba que si IS rechaza el token, la petición se
// reintenta una sola vez con uno nuevo.
func TestCallWSO2ISReintento(t *testing.T) {
	var tokens, peticiones int
	valido := "nuevo"
	mux := http.NewServeMux()
	mux.HandleFunc("POST /oauth2/token", func(w http.ResponseWriter, r *http.Request) {
		tokens++
		responderJSON(t, w, map[string]any{"access_token": "nuevo", "expires_in": 3600})
	})
	mux.HandleFunc("GET /scim2/Users", func(w http.ResponseWriter, r *http.Request) {
		peticiones++
		if r.Header.Get("Authorization") != "Bearer "+valido {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		responderJSON(t, w, json.RawMessage(`{"Resources":[]}`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	usarIS(t, srv.URL)
	conToken := func(guardado string) {
		tokenMu.Lock()
		credentials = &clientCredentials{ClientID: "id", ClientSecret: "secret"}
		token, tokenExpiry = guardado, time.Now().Add(time.Hour)
		tokenMu.Unlock()
		tokens, peticiones = 0, 0
	}

	conToken("revocado")
	var list scimList
	require.NoError(t, callWSO2IS(context.Background(), http.MethodGet, srv.URL+"/scim2/Users", nil, &list))
	assert.Equal(t, 1, tokens, "tokens pedidos")
	assert.Equal(t, 2, peticiones, "peticiones a IS")

	conToken("revocado")
	valido = "ninguno"
	assert.ErrorContains(t, callWSO2IS(context.Background(), http.MethodGet, srv.URL+"/scim2/Users", nil, &list), "IS respondió HTTP 401")
	assert.Equal(t, 2, peticiones, "peticiones a IS")
}

// responderJSON escribe v como JSON en la respuesta, y hace fallar la prueba si
// no puede.
func responderJSON(t *testing.T, w http.ResponseWriter, v any) {
	t.Helper()
	if err := json.NewEncoder(w).Encode(v); err != nil {
		t.Errorf("respuesta del IS falso: %v", err)
	}
}

func TestToUsuarioGrupos(t *testing.T) {
	var u scimUser
	require.NoError(t, json.Unmarshal([]byte(`{
		"groups": [{"display": "GRUPO"}, {"display": "Internal/otro"}, {"display": "Application/app"}, {"display": "application/otra"}, {"display": "OTRO_GRUPO"}],
		"roles": [{"display": "selfsignup", "audienceType": "organization"}, {"display": "OTRO_ROL", "audienceType": "organization"}]
	}`), &u))
	usuario := toUsuario(u)
	assert.Equal(t, []string{"Internal/everyone", "Internal/selfsignup"}, usuario.Roles)
	assert.Equal(t, []string{"GRUPO", "Internal/otro", "Application/app", "application/otra", "OTRO_GRUPO"}, usuario.Grupos)
}

// usarIS dirige las peticiones a IS a url hasta que termine la prueba.
func usarIS(t *testing.T, url string) {
	t.Helper()
	anterior := wso2ISBasePath
	wso2ISBasePath = url
	t.Cleanup(func() { wso2ISBasePath = anterior })
}

// usarDominio usa dominio como dominio institucional hasta que termine la prueba.
func usarDominio(t *testing.T, dominio string) {
	t.Helper()
	anterior := dominioInstitucional
	dominioInstitucional = dominio
	t.Cleanup(func() { dominioInstitucional = anterior })
}
