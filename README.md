# L’MOR Backend

API Next.js untuk katalog, stok per warna dan ukuran, akun pelanggan, pesanan, pengelolaan superadmin, dan unggahan foto. Kode UI storefront dan dashboard berada di proyek L’MOR Commerce.

## Docker Desktop

Gunakan Node.js 24+ dan Docker Desktop. Jalankan `npm run docker:up`, lalu buka `http://localhost:5184/api/health/`. Data SQLite tersimpan di volume Compose. Saat setup pertama, pengaturan admin, password, kunci TOTP, dan kunci enkripsi dibuat di `.runtime/docker.env` dengan izin 0600. Jangan bagikan file tersebut. Daftarkan kunci TOTP di autentikator dengan SHA-1, enam digit, dan interval 30 detik. Simpan backup volume bersama kunci enkripsi.

## Endpoint

| Metode | Path                                                                            | Akses        |
| ------ | ------------------------------------------------------------------------------- | ------------ |
| GET    | `/api/health/`                                                                  | Publik       |
| GET    | `/api/shop/catalog/`, `/api/shop/product/?id=essential-tee`                     | Publik       |
| GET    | `/api/shop/account/`                                                            | Sesi sendiri |
| GET    | `/api/shop/orders/`                                                             | Pelanggan    |
| GET    | `/api/shop/admin-catalog/`, `/api/shop/admin-orders/`, `/api/shop/admin-audit/` | Superadmin   |
| POST   | `/api/shop/register/`, `/api/shop/login/`, `/api/shop/logout/`                  | Akun         |
| POST   | `/api/shop/checkout/`                                                           | Pelanggan    |
| POST   | `/api/shop/product/`, `/api/shop/stock/`, `/api/shop/order/`                    | Superadmin   |
| POST   | `/api/admin-media/`                                                             | Superadmin   |
| GET    | `/api/media/{id}/`                                                              | Foto WebP    |

Mutasi memerlukan `Origin` yang cocok dengan `APP_ORIGIN`. API JSON memakai `Content-Type: application/json`. Upload menerima byte foto JPEG, PNG, atau WebP. Cookie sesi dikirim oleh server berdasarkan origin. Untuk menghubungkan frontend browser, proxy `/api/` dan `/media/` dari origin frontend ke backend dan tetapkan `APP_ORIGIN` ke origin eksternal yang sama. Frontend sebelumnya masih memakai backend terintegrasi sampai dihubungkan ke repo ini.

Lokasi penyimpanan dan konfigurasi server memakai variabel `LMOR_DB_PATH`, `LMOR_DATA_KEY`, `LMOR_ADMIN_EMAIL`, `LMOR_ADMIN_PASSWORD`, `LMOR_ADMIN_TOTP`, dan `LMOR_SEED_STOCK`. Kunci sensitif juga mendukung varian `_FILE` untuk secret mount. Gunakan origin HTTPS untuk produksi.

Jalankan `npm install`, `npm test`, dan `npm run build` untuk pemeriksaan lokal.

Atribusi foto katalog tersedia di [THIRD_PARTY_ASSETS.md](./THIRD_PARTY_ASSETS.md).
